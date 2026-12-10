package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"gosuda.org/dalbang/internal/port"
)

const (
	// exportBatch is how many events one pass reads and sends.
	exportBatch = 256
	// exportInterval is how long the export waits once it has caught up
	// with the event log, and after its first failure in a row.
	exportInterval = 2 * time.Second
	// exportBackoffMax bounds the wait after failures in a row.
	exportBackoffMax = time.Minute
)

// ExportTelemetry sends the event log to the operator's collector until
// ctx ends, and then returns nil; a server without one returns at once. It
// reads after the export cursor, sends the records Exported admits and
// moves the cursor past the batch only once the collector has acknowledged
// it, so a restart resends at most the batch it was sending and skips no
// event: each record carries its Seq for the collector to drop a resent
// one. A failed pass goes to report and is retried, waiting twice as long
// after each failure in a row up to a minute, since a collector that
// refuses a batch for good holds the export there until its operator
// fixes it.
func (a *App) ExportTelemetry(ctx context.Context, report func(error)) error {
	if a.telemetry == nil {
		return nil
	}

	backoff := exportInterval

	for {
		n, err := a.exportPass(ctx)
		if err != nil && ctx.Err() == nil {
			report(fmt.Errorf("export telemetry: %w", err))
		}

		var wait time.Duration

		wait, backoff = exportPace(n, err, backoff)
		if !waitFor(ctx, wait) {
			return nil
		}
	}
}

// exportPace returns how long to wait before the next pass, and the wait
// after a failure that follows it: no wait after a full batch, which
// leaves more to read; the backoff after a failure, doubled for the next;
// the interval otherwise.
func exportPace(n int, err error, backoff time.Duration) (wait, next time.Duration) {
	switch {
	case err != nil:
		return backoff, min(2*backoff, exportBackoffMax)
	case n == exportBatch:
		return 0, exportInterval
	default:
		return exportInterval, exportInterval
	}
}

// waitFor waits d, and reports false when ctx ends first.
func waitFor(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// exportPass sends the records of up to exportBatch events after the
// cursor and moves the cursor past them, returning how many events it
// read.
func (a *App) exportPass(ctx context.Context) (int, error) {
	var (
		events  []port.Event
		records []port.TelemetryRecord
	)

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		cursor, err := tx.ExportCursor(ctx)
		if err != nil {
			return err
		}

		if events, err = tx.Events(ctx, cursor, exportBatch); err != nil {
			return err
		}

		records, err = telemetryRecords(events)

		return err
	})
	if err != nil || len(events) == 0 {
		return 0, err
	}

	if len(records) > 0 {
		if err := a.telemetry.ExportTelemetry(ctx, records); err != nil {
			return 0, err
		}
	}

	err = a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return tx.SetExportCursor(ctx, events[len(events)-1].Seq)
	})
	if err != nil {
		return 0, fmt.Errorf("move the export cursor: %w", err)
	}

	return len(events), nil
}

// telemetryRecords returns the records of events the export sends, by the
// team and Action Recording each event was stamped with when appended.
func telemetryRecords(events []port.Event) ([]port.TelemetryRecord, error) {
	var records []port.TelemetryRecord

	for _, e := range events {
		if !port.Exported(e.Kind, e.Recorded) {
			continue
		}

		attrs, err := telemetryAttributes(e)
		if err != nil {
			return nil, fmt.Errorf("event %d: %w", e.Seq, err)
		}

		records = append(records, port.TelemetryRecord{
			Seq: e.Seq, Time: e.Time, Kind: e.Kind, Stream: e.Stream, Actor: e.Actor, Team: e.Team, Attributes: attrs,
		})
	}

	return records, nil
}

// teamLookup finds the team an event concerns, keeping what it read for
// the rest of one append.
type teamLookup struct {
	tx      port.RepoTx
	members map[port.AccountID]*port.Membership
	teams   map[port.TeamID]port.Team
}

func newTeamLookup(tx port.RepoTx) teamLookup {
	return teamLookup{tx: tx, members: map[port.AccountID]*port.Membership{}, teams: map[port.TeamID]port.Team{}}
}

// stamp sets e.Team and e.Recorded for an event the export may send, as
// the team stands now, when e happens.
func (l teamLookup) stamp(ctx context.Context, e *port.Event) error {
	if !slices.Contains(port.AuditKinds, e.Kind) && !slices.Contains(port.ActionKinds, e.Kind) {
		return nil
	}

	team, err := l.of(ctx, *e)
	if err != nil {
		return fmt.Errorf("the team of a %s event: %w", e.Kind, err)
	}

	e.Team, e.Recorded = team.ID, team.Policy.ActionRecording

	return nil
}

// of returns the team e concerns, the zero Team for none: the team of a
// team stream; for a bot's stream, its owner's; otherwise the team of the
// account the stream or the actor names.
func (l teamLookup) of(ctx context.Context, e port.Event) (port.Team, error) {
	if id, ok := strings.CutPrefix(e.Stream, "team/"); ok {
		return l.team(ctx, port.TeamID(id))
	}

	account, err := l.accountOf(ctx, e)
	if err != nil || account == "" {
		return port.Team{}, err
	}

	m, ok := l.members[account]
	if !ok {
		found, err := l.tx.Membership(ctx, account)

		switch {
		case err == nil:
			m = &found
		case !errors.Is(err, port.ErrNotFound):
			return port.Team{}, err
		}

		l.members[account] = m
	}

	if m == nil {
		return port.Team{}, nil
	}

	return l.team(ctx, m.Team)
}

func (l teamLookup) accountOf(ctx context.Context, e port.Event) (port.AccountID, error) {
	if id, ok := strings.CutPrefix(e.Stream, "bot/"); ok {
		b, err := l.tx.Bot(ctx, port.BotID(id))
		if errors.Is(err, port.ErrNotFound) {
			return "", nil
		}

		return b.Owner, err
	}

	for _, name := range []string{e.Stream, e.Actor} {
		if id, ok := strings.CutPrefix(name, "account/"); ok {
			return port.AccountID(id), nil
		}
	}

	return "", nil
}

func (l teamLookup) team(ctx context.Context, id port.TeamID) (port.Team, error) {
	t, ok := l.teams[id]
	if ok {
		return t, nil
	}

	t, err := l.tx.Team(ctx, id)
	if err != nil {
		return port.Team{}, err
	}

	l.teams[id] = t

	return t, nil
}

// telemetryAttributes are the fields of e's payload the export may send:
// IDs, names of states and kinds, roles, counts and times, field by field
// for each exported kind. No free text goes, such as an account's name or
// email, a team's name, a policy's rules or a review's words.
func telemetryAttributes(e port.Event) (map[string]string, error) {
	switch e.Kind {
	case port.KindSetupClaimed:
		return attrs(e, func(p port.SetupClaimed) map[string]string {
			return map[string]string{"account_id": string(p.AccountID)}
		})
	case port.KindAccountCreated:
		return attrs(e, func(p port.AccountCreated) map[string]string {
			return map[string]string{"account_id": string(p.AccountID), "role": string(p.Role)}
		})
	case port.KindAccountEmailChanged:
		return attrs(e, func(p port.AccountEmailChanged) map[string]string {
			return map[string]string{"account_id": string(p.AccountID)}
		})
	case port.KindAccountEmailConfirmed:
		return attrs(e, func(p port.AccountEmailConfirmed) map[string]string {
			return map[string]string{"account_id": string(p.AccountID)}
		})
	case port.KindSessionStarted:
		return attrs(e, func(p port.SessionStarted) map[string]string {
			return map[string]string{"session_id": string(p.SessionID), "account_id": string(p.AccountID)}
		})
	case port.KindSessionRevoked:
		return attrs(e, func(p port.SessionRevoked) map[string]string {
			return map[string]string{"session_id": string(p.SessionID), "reason": string(p.Reason)}
		})
	case port.KindInviteCreated:
		return attrs(e, func(p port.InviteCreated) map[string]string {
			return map[string]string{"invite_id": string(p.InviteID), "role": string(p.Role), "expires_at": timeAttr(p.ExpiresAt)}
		})
	case port.KindInviteAccepted:
		return attrs(e, func(p port.InviteAccepted) map[string]string {
			return map[string]string{"invite_id": string(p.InviteID), "account_id": string(p.AccountID)}
		})
	default:
		return teamAttributes(e)
	}
}

// teamAttributes are telemetryAttributes of the team kinds.
func teamAttributes(e port.Event) (map[string]string, error) {
	switch e.Kind {
	case port.KindTeamCreated:
		return attrs(e, func(p port.TeamCreated) map[string]string {
			return map[string]string{"team_id": string(p.Team), "owner": string(p.Owner)}
		})
	case port.KindTeamMemberAdded:
		return attrs(e, func(p port.TeamMemberAdded) map[string]string {
			return map[string]string{"account_id": string(p.Account), "role": string(p.Role), "invite_id": string(p.Invite)}
		})
	case port.KindTeamMemberRoleChanged:
		return attrs(e, func(p port.TeamMemberRoleChanged) map[string]string {
			return map[string]string{"account_id": string(p.Account), "from": string(p.From), "to": string(p.To)}
		})
	case port.KindTeamMemberRemoved:
		return attrs(e, func(p port.TeamMemberRemoved) map[string]string {
			return map[string]string{"account_id": string(p.Account), "role": string(p.Role)}
		})
	case port.KindTeamPolicyChanged:
		return attrs(e, func(p port.TeamPolicyChanged) map[string]string {
			return map[string]string{
				"network_mode":     string(p.Policy.Network.Mode),
				"network_rules":    strconv.Itoa(len(p.Policy.Network.Rules)),
				"root_commands":    strconv.FormatBool(p.Policy.RootCommands),
				"messages_days":    strconv.Itoa(p.Policy.Retention.MessagesDays),
				"computers_days":   strconv.Itoa(p.Policy.Retention.ComputersDays),
				"action_recording": strconv.FormatBool(p.Policy.ActionRecording),
			}
		})
	case port.KindTeamSSOChanged:
		return attrs(e, func(p port.TeamSSOChanged) map[string]string {
			return map[string]string{"client_id": p.ClientID}
		})
	case port.KindBotSharingChanged:
		return attrs(e, func(p port.BotSharingChanged) map[string]string {
			return map[string]string{"bot_id": string(p.Bot), "shared": strconv.FormatBool(p.Shared)}
		})
	case port.KindRetentionSwept:
		return attrs(e, func(p port.RetentionSwept) map[string]string {
			return map[string]string{"messages": strconv.Itoa(p.Messages), "events": strconv.Itoa(p.Events), "computers": strconv.Itoa(len(p.Computers))}
		})
	default:
		return actionAttributes(e)
	}
}

// actionAttributes are telemetryAttributes of Action Recording's kinds.
func actionAttributes(e port.Event) (map[string]string, error) {
	switch e.Kind {
	case port.KindToolCalled:
		return attrs(e, func(p port.ToolCalled) map[string]string {
			return map[string]string{
				"task_id": string(p.Task), "call_id": string(p.Call), "tool": string(p.Tool), "effect": string(p.Effect), "digest": digestAttr(p.Digest),
			}
		})
	case port.KindToolFinished:
		return attrs(e, func(p port.ToolFinished) map[string]string {
			return map[string]string{
				"task_id": string(p.Task), "call_id": string(p.Call), "status": string(p.Status), "result_bytes": strconv.FormatInt(p.ResultBytes, 10),
			}
		})
	case port.KindApprovalDecided:
		return attrs(e, func(p port.ApprovalDecided) map[string]string {
			return map[string]string{
				"approval_id": string(p.Approval), "digest": digestAttr(p.Digest), "verdict": string(p.Verdict), "source": string(p.Source), "rule_id": string(p.Rule),
			}
		})
	case port.KindReviewDenied:
		return attrs(e, func(p port.ReviewDenied) map[string]string {
			return map[string]string{"task_id": string(p.Task), "call_id": string(p.Call), "tool": string(p.Tool), "digest": digestAttr(p.Digest)}
		})
	default:
		return nil, fmt.Errorf("the export has no attributes for kind %s", e.Kind)
	}
}

// attrs decodes e's payload as T and returns pick of it, without the
// empty values.
func attrs[T any](e port.Event, pick func(T) map[string]string) (map[string]string, error) {
	var p T
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		return nil, fmt.Errorf("decode %s: %w", e.Kind, err)
	}

	picked := pick(p)
	for k, v := range picked {
		if v == "" {
			delete(picked, k)
		}
	}

	return picked, nil
}

func timeAttr(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func digestAttr(d port.CallDigest) string {
	text, _ := d.MarshalText()

	return string(text)
}
