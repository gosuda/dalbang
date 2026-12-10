package memrepo

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// identityKey is an issuer and a subject there.
type identityKey struct {
	issuer, subject string
}

// inTeam reports whether account is in team.
func (d *data) inTeam(team port.TeamID, account port.AccountID) bool {
	m, ok := d.members[account]

	return ok && team != "" && m.Team == team
}

// checkPlacement refuses what dal's invites table refuses of an invite's
// team placement.
func (d *data) checkPlacement(inv port.InviteRecord) error {
	switch {
	case inv.Team == "" && inv.TeamRole == "":
		return nil
	case !hasKey(d.teams, inv.Team):
		return fmt.Errorf("memrepo: invite %s names team %s, which is not stored", inv.ID, inv.Team)
	case inv.TeamRole != port.TeamManager && inv.TeamRole != port.TeamMember, inv.Role != port.RoleMember:
		return fmt.Errorf("memrepo: invite %s places into a team as %q with role %q", inv.ID, inv.TeamRole, inv.Role)
	default:
		return nil
	}
}

func ownTeam(t port.Team) port.Team {
	t.Policy.Network.Rules = slices.Clone(t.Policy.Network.Rules)

	return t
}

func (t *tx) CreateTeam(ctx context.Context, team port.Team, owner port.AccountID) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case team.Policy.Validate() != nil:
		return fmt.Errorf("memrepo: team %s has an invalid policy", team.ID)
	case hasKey(d.teams, team.ID):
		return port.ErrConflict
	}

	d.teams[team.ID] = ownTeam(team)

	if err := t.AddMember(ctx, port.Membership{Team: team.ID, Account: owner, Role: port.TeamOwner, Since: team.CreatedAt}); err != nil {
		delete(d.teams, team.ID)

		return err
	}

	return nil
}

func (t *tx) Team(_ context.Context, id port.TeamID) (port.Team, error) {
	team, err := lookup(t, func(d *data) (port.Team, bool) {
		team, ok := d.teams[id]

		return team, ok
	})

	return ownTeam(team), err
}

func (t *tx) Teams(context.Context) ([]port.Team, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	teams := make([]port.Team, 0, len(d.teams))
	for _, team := range d.teams {
		teams = append(teams, ownTeam(team))
	}

	slices.SortFunc(teams, func(a, b port.Team) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})

	return teams, nil
}

func (t *tx) UpdateTeam(_ context.Context, team port.Team) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	stored, ok := d.teams[team.ID]

	switch {
	case !ok:
		return port.ErrNotFound
	case team.Policy.Validate() != nil:
		return fmt.Errorf("memrepo: team %s has an invalid policy", team.ID)
	default:
		team.CreatedAt = stored.CreatedAt
		d.teams[team.ID] = ownTeam(team)

		return nil
	}
}

func (t *tx) Membership(_ context.Context, account port.AccountID) (port.Membership, error) {
	return lookup(t, func(d *data) (port.Membership, bool) {
		m, ok := d.members[account]

		return m, ok
	})
}

func (t *tx) Members(_ context.Context, team port.TeamID) ([]port.Membership, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	var members []port.Membership
	for _, m := range d.members {
		if m.Team == team {
			members = append(members, m)
		}
	}

	slices.SortFunc(members, func(a, b port.Membership) int {
		return cmp.Or(a.Since.Compare(b.Since), cmp.Compare(a.Account, b.Account))
	})

	return members, nil
}

func (t *tx) AddMember(_ context.Context, m port.Membership) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case m.Role.Validate() != nil:
		return fmt.Errorf("memrepo: membership of %s has an invalid role", m.Account)
	case hasKey(d.members, m.Account):
		return port.ErrConflict
	case !hasKey(d.teams, m.Team), !hasKey(d.accounts, m.Account):
		return fmt.Errorf("memrepo: membership of %s in %s names what is not stored", m.Account, m.Team)
	default:
		d.members[m.Account] = m

		return nil
	}
}

// lastOwner reports whether m is its team's only owner.
func (d *data) lastOwner(m port.Membership) bool {
	if m.Role != port.TeamOwner {
		return false
	}

	for _, other := range d.members {
		if other.Team == m.Team && other.Account != m.Account && other.Role == port.TeamOwner {
			return false
		}
	}

	return true
}

// shares reports whether account shares a bot or a skill with team.
func (d *data) shares(team port.TeamID, account port.AccountID) bool {
	for _, b := range d.bots {
		if b.Owner == account && b.Team == team {
			return true
		}
	}

	for _, s := range d.skills {
		if s.Owner == account && s.Team == team {
			return true
		}
	}

	return false
}

func (t *tx) SetMemberRole(_ context.Context, team port.TeamID, account port.AccountID, role port.TeamRole) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	m, ok := d.members[account]

	switch {
	case role.Validate() != nil:
		return fmt.Errorf("memrepo: role %q is invalid", role)
	case !ok || m.Team != team:
		return port.ErrNotFound
	case role != port.TeamOwner && d.lastOwner(m):
		return port.ErrConflict
	default:
		m.Role = role
		d.members[account] = m

		return nil
	}
}

func (t *tx) RemoveMember(_ context.Context, team port.TeamID, account port.AccountID) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	m, ok := d.members[account]

	switch {
	case !ok || m.Team != team:
		return port.ErrNotFound
	case d.lastOwner(m), d.shares(team, account):
		return port.ErrConflict
	default:
		delete(d.members, account)

		return nil
	}
}

func (t *tx) PutSSOProvider(_ context.Context, p port.SSOProvider) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	if p.ClientSecret.Validate() != nil || !hasKey(d.teams, p.Team) {
		return fmt.Errorf("memrepo: SSO provider of team %s has an unsealed secret or no stored team", p.Team)
	}

	for _, other := range d.providers {
		if other.Team != p.Team && other.EmailDomain == p.EmailDomain {
			return port.ErrConflict
		}
	}

	p.ClientSecret = slices.Clone(p.ClientSecret)
	d.providers[p.Team] = p

	return nil
}

func (t *tx) SSOProvider(_ context.Context, team port.TeamID) (port.SSOProvider, error) {
	return lookup(t, func(d *data) (port.SSOProvider, bool) {
		p, ok := d.providers[team]

		return p, ok
	})
}

func (t *tx) SSOProviderByDomain(_ context.Context, domain string) (port.SSOProvider, error) {
	return lookup(t, func(d *data) (port.SSOProvider, bool) {
		for _, p := range d.providers {
			if p.EmailDomain == domain {
				return p, true
			}
		}

		return port.SSOProvider{}, false
	})
}

func (t *tx) DeleteSSOProvider(_ context.Context, team port.TeamID) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case !hasKey(d.providers, team):
		return port.ErrNotFound
	default:
		delete(d.providers, team)

		return nil
	}
}

func (t *tx) CreateSSOIdentity(_ context.Context, id port.SSOIdentity) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	for _, other := range d.idents {
		if other.Issuer == id.Issuer && other.Account == id.Account {
			return port.ErrConflict
		}
	}

	switch key := (identityKey{id.Issuer, id.Subject}); {
	case hasKey(d.idents, key):
		return port.ErrConflict
	case !hasKey(d.accounts, id.Account):
		return fmt.Errorf("memrepo: identity names account %s, which is not stored", id.Account)
	default:
		d.idents[key] = id

		return nil
	}
}

func (t *tx) SSOIdentity(_ context.Context, issuer, subject string) (port.SSOIdentity, error) {
	return lookup(t, func(d *data) (port.SSOIdentity, bool) {
		id, ok := d.idents[identityKey{issuer, subject}]

		return id, ok
	})
}

func (t *tx) CreateSSOFlow(_ context.Context, f port.SSOFlow) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case hasKey(d.flows, f.StateHash):
		return port.ErrConflict
	case f.Verifier.Validate() != nil, f.ReturnTo.Validate() != nil, len(f.ClientChallenge) != 43,
		!hasKey(d.teams, f.Team), f.Link != "" && !hasKey(d.accounts, f.Link):
		return errors.New("memrepo: the SSO flow breaks what dal's sso_flows table holds")
	default:
		f.Verifier = slices.Clone(f.Verifier)
		d.flows[f.StateHash] = f

		return nil
	}
}

func (t *tx) TakeSSOFlow(_ context.Context, h port.TokenHash) (port.SSOFlow, error) {
	d, err := t.live()
	if err != nil {
		return port.SSOFlow{}, err
	}

	f, ok := d.flows[h]
	if !ok {
		return port.SSOFlow{}, port.ErrNotFound
	}

	delete(d.flows, h)

	return f, nil
}

func (t *tx) CreateSSOGrant(_ context.Context, g port.SSOGrant) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case hasKey(d.grants, g.CodeHash):
		return port.ErrConflict
	case len(g.ClientChallenge) != 43, !hasKey(d.accounts, g.Account):
		return errors.New("memrepo: the SSO grant breaks what dal's sso_grants table holds")
	default:
		d.grants[g.CodeHash] = g

		return nil
	}
}

func (t *tx) TakeSSOGrant(_ context.Context, h port.TokenHash) (port.SSOGrant, error) {
	d, err := t.live()
	if err != nil {
		return port.SSOGrant{}, err
	}

	g, ok := d.grants[h]
	if !ok {
		return port.SSOGrant{}, port.ErrNotFound
	}

	delete(d.grants, h)

	return g, nil
}

func (t *tx) DropLapsedSignIns(_ context.Context, now time.Time) (int, error) {
	d, err := t.live()
	if err != nil {
		return 0, err
	}

	before := len(d.flows) + len(d.grants)
	maps.DeleteFunc(d.flows, func(_ port.TokenHash, f port.SSOFlow) bool { return !f.ExpiresAt.After(now) })
	maps.DeleteFunc(d.grants, func(_ port.TokenHash, g port.SSOGrant) bool { return !g.ExpiresAt.After(now) })

	return before - len(d.flows) - len(d.grants), nil
}

func (t *tx) TranscriptAppendTimes(_ context.Context, bot port.BotID) ([]time.Time, error) {
	d, err := t.live()

	switch {
	case err != nil:
		return nil, err
	case !hasKey(d.bots, bot):
		return nil, port.ErrNotFound
	}

	times := make([]time.Time, len(d.messages[bot]))
	for i, m := range d.messages[bot] {
		times[i] = m.appended
	}

	return times, nil
}

func (t *tx) KeepTaint(_ context.Context, bot port.BotID) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	b, ok := d.bots[bot]
	if !ok {
		return port.ErrNotFound
	}

	b.ReadOutside = true
	d.bots[bot] = b

	return nil
}

func (t *tx) DropTranscriptPrefix(_ context.Context, bot port.BotID, n int) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case n < 0 || n > len(d.messages[bot]):
		return fmt.Errorf("memrepo: drop %d messages of bot %s, which has %d", n, bot, len(d.messages[bot]))
	default:
		d.messages[bot] = slices.Clone(d.messages[bot][n:])

		return nil
	}
}

func (t *tx) DropStreamEvents(_ context.Context, stream string, before time.Time, upTo int64) (int, error) {
	d, err := t.live()
	if err != nil {
		return 0, err
	}

	kept, leading := d.events[:0:0], true
	for _, e := range d.events {
		if e.Stream == stream && e.Seq <= upTo {
			leading = leading && e.Time.Before(before)
			if leading {
				continue
			}
		}

		kept = append(kept, e)
	}

	dropped := len(d.events) - len(kept)
	d.events = kept

	return dropped, nil
}

func (t *tx) DropChannelMessages(_ context.Context, bot port.BotID, before time.Time) (int, error) {
	d, err := t.live()
	if err != nil {
		return 0, err
	}

	dropped := 0

	for id, m := range d.inbox {
		if m.Task != "" && m.ReceivedAt.Before(before) && d.channels[m.Channel].Channel.Bot == bot {
			delete(d.inbox, id)

			dropped++
		}
	}

	return dropped, nil
}

func (t *tx) DropAttentions(_ context.Context, bot port.BotID, before time.Time) (int, error) {
	d, err := t.live()
	if err != nil {
		return 0, err
	}

	dropped := len(d.attention)
	maps.DeleteFunc(d.attention, func(_ port.AttentionID, a port.Attention) bool {
		return a.Bot == bot && a.End != nil && a.RaisedAt.Before(before)
	})

	return dropped - len(d.attention), nil
}

func (t *tx) LastTaskStart(_ context.Context, owner port.AccountID) (time.Time, error) {
	d, err := t.live()
	if err != nil {
		return time.Time{}, err
	}

	var last time.Time
	found := false
	for _, task := range d.tasks {
		if d.bots[task.Bot].Owner == owner && (!found || task.CreatedAt.After(last)) {
			last, found = task.CreatedAt, true
		}
	}

	if !found {
		return time.Time{}, port.ErrNotFound
	}

	return last, nil
}

func (t *tx) ExportCursor(context.Context) (int64, error) {
	d, err := t.live()
	if err != nil {
		return 0, err
	}

	return d.cursor, nil
}

func (t *tx) SetExportCursor(_ context.Context, seq int64) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case seq < d.cursor:
		return port.ErrConflict
	default:
		d.cursor = seq

		return nil
	}
}
