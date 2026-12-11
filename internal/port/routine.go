package port

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	// Embedding the zone database makes ScheduleTrigger.Validate, and the
	// stores that apply it, judge a time zone alike on every host, with or
	// without zoneinfo files.
	_ "time/tzdata"
)

// RoutineID identifies a routine; like every ID here it is opaque.
type RoutineID string

// TriggerID identifies one trigger of a routine; like every ID here it is
// opaque.
type TriggerID string

// RoutineRunID identifies one run of a routine; like every ID here it is
// opaque.
type RoutineRunID string

// TriggerKind names what starts a routine's run.
type TriggerKind string

const (
	TriggerSchedule  TriggerKind = "schedule"
	TriggerWebhook   TriggerKind = "webhook"
	TriggerPageWatch TriggerKind = "page_watch"
	TriggerEmail     TriggerKind = "email"
)

// TriggerSpec is what one trigger watches. Only the trigger types of this
// package implement it, so a routine holds no other kind.
type TriggerSpec interface {
	Kind() TriggerKind
	// Validate checks the spec as a client sends it.
	Validate() error
	sealedTrigger()
}

// ScheduleSyntax names the language of a schedule's rule.
type ScheduleSyntax string

const (
	// ScheduleCron: five fields, minute hour day-of-month month
	// day-of-week, as crontab(5) has them.
	ScheduleCron ScheduleSyntax = "cron"
	// ScheduleRRule: an RFC 5545 RRULE value, such as
	// FREQ=WEEKLY;BYDAY=MO;BYHOUR=9;BYMINUTE=0, without the "RRULE:" name.
	ScheduleRRule ScheduleSyntax = "rrule"
)

// ScheduleTrigger runs the routine at the times its rule gives, read in its
// time zone.
type ScheduleTrigger struct {
	Syntax ScheduleSyntax `json:"syntax"`
	Rule   string         `json:"rule"`
	// TimeZone is an IANA name, such as Asia/Seoul or UTC.
	TimeZone string `json:"time_zone"`
}

// WebhookTrigger runs the routine when a request to its endpoint carries
// its Bearer key. The key leaves the server once, when the trigger is made;
// storage keeps only its hash.
type WebhookTrigger struct {
	KeyHash TokenHash `json:"-"`
}

// PageChange says what counts as a change of a watched page.
type PageChange string

const (
	// ChangeText: the page's readable text differs from the last check.
	ChangeText PageChange = "text"
	// ChangeAppears: PageWatchTrigger.Text is in the page's text now and
	// was not at the last check.
	ChangeAppears PageChange = "appears"
	// ChangeDisappears: PageWatchTrigger.Text was in the page's text at the
	// last check and is not now.
	ChangeDisappears PageChange = "disappears"
)

// PageWatchTrigger runs the routine when a check of a page, every Every,
// finds the change Change names. The page's text is outside content: a run
// it starts reads it as untrusted (Invariant 5).
type PageWatchTrigger struct {
	URL    string        `json:"url"`
	Every  time.Duration `json:"every"`
	Change PageChange    `json:"change"`
	// Text is the phrase of ChangeAppears and ChangeDisappears, and empty
	// for ChangeText.
	Text string `json:"text,omitempty"`
}

// EmailTrigger runs the routine for each new message in a mailbox folder
// that passes its filter. The server signs in over IMAP with implicit TLS
// using the username and password of Mailbox, a login item of the routine
// owner's vault whose origins list https://<Host>, so the password goes to no
// host its owner did not list. Choosing the item is the owner's allow of that
// use; the value reaches no model. Messages are outside content: a run they
// start reads them as untrusted (Invariant 5).
type EmailTrigger struct {
	Mailbox VaultItemID `json:"mailbox_item"`
	// Host is the IMAP server's domain name, Port its TLS port.
	Host   string `json:"host"`
	Port   int    `json:"port"`
	Folder string `json:"folder"`
	// From keeps only messages whose sender the recipient pattern covers,
	// as an address or an @domain; empty keeps every sender.
	From string `json:"from,omitempty"`
	// SubjectContains keeps only messages whose subject holds it, ignoring
	// letter case; empty keeps every subject.
	SubjectContains string `json:"subject_contains,omitempty"`
}

// Kind implements TriggerSpec.
func (ScheduleTrigger) Kind() TriggerKind { return TriggerSchedule }

// Kind implements TriggerSpec.
func (WebhookTrigger) Kind() TriggerKind { return TriggerWebhook }

// Kind implements TriggerSpec.
func (PageWatchTrigger) Kind() TriggerKind { return TriggerPageWatch }

// Kind implements TriggerSpec.
func (EmailTrigger) Kind() TriggerKind { return TriggerEmail }

func (ScheduleTrigger) sealedTrigger()  {}
func (WebhookTrigger) sealedTrigger()   {}
func (PageWatchTrigger) sealedTrigger() {}
func (EmailTrigger) sealedTrigger()     {}

const (
	maxScheduleRuleBytes = 512
	// MinPageWatchEvery is the shortest wait between two checks of a page.
	MinPageWatchEvery = 15 * time.Minute
	maxURLBytes       = 2048
	maxPhraseRunes    = 200
	maxFolderRunes    = 200
	imapsPort         = 993
)

// Validate checks the rule's shape and the time zone: a cron rule has five
// fields of digits, letters and * , - /, and an RRULE value is
// NAME=VALUE parts joined by ; with a FREQ part. Whether the rule names any
// time at all is the scheduler's to judge when the routine is saved, which
// fails with an *InvalidError for trigger.rule.
func (s ScheduleTrigger) Validate() error {
	var shape bool

	switch s.Syntax {
	case ScheduleCron:
		fields := strings.Fields(s.Rule)
		shape = len(fields) == 5 && !strings.ContainsFunc(s.Rule, func(r rune) bool {
			return !isASCIIAlnum(r) && !strings.ContainsRune("*,-/ ", r)
		})
	case ScheduleRRule:
		shape = rruleShape(s.Rule)
	default:
		return &InvalidError{Field: "trigger.syntax", Reason: "must be cron or rrule"}
	}

	if !shape || len(s.Rule) > maxScheduleRuleBytes {
		return &InvalidError{Field: "trigger.rule", Reason: fmt.Sprintf("must be a %s rule of at most %d bytes", s.Syntax, maxScheduleRuleBytes)}
	}

	if _, err := time.LoadLocation(s.TimeZone); err != nil || s.TimeZone == "" || s.TimeZone == "Local" {
		return &InvalidError{Field: "trigger.time_zone", Reason: "must be an IANA time zone such as Asia/Seoul or UTC"}
	}

	return nil
}

func rruleShape(rule string) bool {
	parts := strings.Split(rule, ";")
	freq := false

	for _, part := range parts {
		name, value, ok := strings.Cut(part, "=")
		if !ok || name == "" || value == "" || strings.ContainsFunc(name, func(r rune) bool { return (r < 'A' || r > 'Z') && r != '-' }) ||
			strings.ContainsFunc(value, func(r rune) bool { return !isASCIIAlnum(r) && !strings.ContainsRune(",-+:", r) }) {
			return false
		}

		freq = freq || name == "FREQ"
	}

	return freq
}

func isASCIIAlnum(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

// Validate has nothing to check: the server makes the key.
func (WebhookTrigger) Validate() error { return nil }

// Validate accepts an https URL with a host and no credentials, checked at
// least every MinPageWatchEvery, and a phrase exactly for the changes that
// need one.
func (w PageWatchTrigger) Validate() error {
	var errs []error

	if err := CheckHTTPSURL("trigger.url", w.URL); err != nil {
		errs = append(errs, err)
	}

	if w.Every < MinPageWatchEvery {
		errs = append(errs, &InvalidError{Field: "trigger.every", Reason: "must be at least 15 minutes"})
	}

	switch {
	case !slices.Contains([]PageChange{ChangeText, ChangeAppears, ChangeDisappears}, w.Change):
		errs = append(errs, &InvalidError{Field: "trigger.change", Reason: "must be text, appears or disappears"})
	case (w.Change == ChangeText) != (w.Text == ""):
		errs = append(errs, &InvalidError{Field: "trigger.text", Reason: "appears and disappears need a phrase, and text takes none"})
	default:
		errs = append(errs, checkText("trigger.text", w.Text, maxPhraseRunes))
	}

	return errors.Join(errs...)
}

// Validate accepts a mailbox item, a domain host, a TLS port and a folder;
// From must be a canonical recipient pattern when set.
func (e EmailTrigger) Validate() error {
	errs := []error{
		required("trigger.mailbox_item", string(e.Mailbox)),
		required("trigger.folder", e.Folder),
		checkText("trigger.folder", e.Folder, maxFolderRunes),
		checkText("trigger.subject_contains", e.SubjectContains, maxPhraseRunes),
	}

	if !canonicalDomain(e.Host) {
		errs = append(errs, &InvalidError{Field: "trigger.host", Reason: "must be a lowercase domain name such as imap.example.com"})
	}

	if e.Port < 1 || e.Port > 65535 {
		errs = append(errs, &InvalidError{Field: "trigger.port", Reason: fmt.Sprintf("must be a TCP port, %d for IMAP over TLS", imapsPort)})
	}

	if e.From != "" && (TargetPattern{Kind: TargetRecipient, Value: e.From}).Validate() != nil {
		errs = append(errs, &InvalidError{Field: "trigger.from", Reason: "must be a lowercase address or @domain"})
	}

	return errors.Join(errs...)
}

// CheckHTTPSURL accepts an absolute https URL with a host and no user
// information or fragment, of at most 2048 bytes.
func CheckHTTPSURL(field, s string) error {
	u, err := url.Parse(s)
	if err != nil || len(s) > maxURLBytes || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
		return &InvalidError{Field: field, Reason: "must be an https URL with a host, no user name or password, and no fragment"}
	}

	return nil
}

// TriggerCursor is where a trigger left off: the page watch's digest of the
// text it saw last, or the email trigger's last message seen, in the form
// the trigger's code picks. Storage keeps it as given.
type TriggerCursor struct {
	Value     string
	CheckedAt time.Time
}

// Trigger is one trigger of a stored routine.
type Trigger struct {
	ID     TriggerID
	Spec   TriggerSpec
	Cursor TriggerCursor
}

// TriggerInput is one trigger as a routine's owner sends it. An ID names a
// trigger the routine has, which keeps its webhook key and cursor; a trigger
// without one is new.
type TriggerInput struct {
	ID   TriggerID
	Spec TriggerSpec
}

// PauseCause says why a routine does not run. Empty means it runs.
type PauseCause string

const (
	// PausedByOwner: its owner paused it; only the owner resumes it.
	PausedByOwner PauseCause = "owner"
	// PausedByRunLimit: its account started MaxRunsPerHour runs within the
	// last hour. It resumes by itself once the hour's runs fall below that.
	PausedByRunLimit PauseCause = "run_limit"
	// PausedByBudget: its owner's tokens this month reached the deployment's
	// TokenBudget. It resumes by itself when the month turns in UTC or the
	// budget grows.
	PausedByBudget PauseCause = "budget"
)

// Validate accepts the three causes and none.
func (c PauseCause) Validate() error {
	if c != "" && !slices.Contains([]PauseCause{PausedByOwner, PausedByRunLimit, PausedByBudget}, c) {
		return fmt.Errorf("unknown pause cause %q", c)
	}

	return nil
}

// Routine is work a bot does by itself when one of its triggers fires: each
// run is a background task (OriginBackground) whose first message is
// Instructions, so its cards lapse after BackgroundCardLifetime.
type Routine struct {
	ID           RoutineID
	Bot          BotID
	Name         string
	Instructions string
	Triggers     []Trigger
	Paused       PauseCause
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// Check reports whether r is a routine storage may keep: a known pause, 1
// to MaxTriggersPerRoutine triggers, each with an ID no other of them has
// and a spec that passes Validate, and webhook key hashes that are set and
// differ.
func (r Routine) Check() error {
	if len(r.Triggers) == 0 || len(r.Triggers) > MaxTriggersPerRoutine {
		return fmt.Errorf("routine %s has %d triggers, not 1 to %d", r.ID, len(r.Triggers), MaxTriggersPerRoutine)
	}

	ids, keys := map[TriggerID]bool{"": true}, map[TokenHash]bool{{}: true}

	for _, t := range r.Triggers {
		if err := t.checkIn(ids, keys); err != nil {
			return fmt.Errorf("routine %s: %w", r.ID, err)
		}
	}

	return r.Paused.Validate()
}

// checkIn refuses t when its ID is among ids or its webhook key hash among
// keys, or its spec fails Validate, and adds its ID and key hash to them.
func (t Trigger) checkIn(ids map[TriggerID]bool, keys map[TokenHash]bool) error {
	if ids[t.ID] || t.Spec == nil || t.Spec.Validate() != nil {
		return fmt.Errorf("trigger %q has no ID, the ID of another trigger, or a spec that fails Validate", t.ID)
	}

	ids[t.ID] = true

	w, ok := t.Spec.(WebhookTrigger)
	if !ok {
		return nil
	}

	if keys[w.KeyHash] {
		return fmt.Errorf("webhook trigger %s has no key hash, or that of another trigger", t.ID)
	}

	keys[w.KeyHash] = true

	return nil
}

// RoutineInput is what a routine's owner sets.
type RoutineInput struct {
	Name         string
	Instructions string
	Triggers     []TriggerInput
	// Paused pauses the routine as PausedByOwner; false resumes it from any
	// pause.
	Paused bool
}

// The limits of routines, applied by RoutineInput.Validate,
// CheckRoutineCount and AdmitRun alone.
const (
	MaxRoutinesPerBot     = 50
	MaxTriggersPerRoutine = 8
	// MinRunGap is the shortest time between the starts of two runs of one
	// routine.
	MinRunGap = 5 * time.Minute
	// MaxRunsPerHour caps the runs one account's routines start in any
	// RunWindow.
	MaxRunsPerHour = 300
	RunWindow      = time.Hour
)

// Validate reports every invalid field; Classify shows the first. A routine
// has 1 to MaxTriggersPerRoutine triggers, and no trigger ID twice.
func (in RoutineInput) Validate() error {
	errs := []error{checkName(in.Name), required("instructions", in.Instructions), checkText("instructions", in.Instructions, maxChatRunes)}

	if len(in.Triggers) == 0 || len(in.Triggers) > MaxTriggersPerRoutine {
		errs = append(errs, &InvalidError{Field: "triggers", Reason: fmt.Sprintf("must hold 1 to %d triggers", MaxTriggersPerRoutine)})
	}

	seen := map[TriggerID]bool{}
	for _, t := range in.Triggers {
		switch {
		case t.Spec == nil:
			errs = append(errs, &InvalidError{Field: "trigger.kind", Reason: "must be schedule, webhook, page_watch or email"})
		case t.ID != "" && seen[t.ID]:
			errs = append(errs, &InvalidError{Field: "trigger.id", Reason: "must name each trigger once"})
		default:
			seen[t.ID] = true
			errs = append(errs, t.Spec.Validate())
		}
	}

	return errors.Join(errs...)
}

// RoutineLimit names one limit of routines.
type RoutineLimit string

const (
	LimitRoutinesPerBot RoutineLimit = "routines_per_bot"
	LimitRunGap         RoutineLimit = "min_gap"
	LimitRunsPerHour    RoutineLimit = "run_limit"
)

// RoutineLimitError refuses what a routine limit forbids. Its code is
// rate_limited for a run, which a later try may pass, and conflict for a
// routine past MaxRoutinesPerBot. Its text, which a client may see, names
// the limit.
type RoutineLimitError struct {
	Limit RoutineLimit
}

func (e *RoutineLimitError) Error() string {
	switch e.Limit {
	case LimitRunGap:
		return fmt.Sprintf("a routine starts at most one run every %v", MinRunGap)
	case LimitRunsPerHour:
		return fmt.Sprintf("an account's routines start at most %d runs an hour", MaxRunsPerHour)
	default:
		return fmt.Sprintf("a bot keeps at most %d routines", MaxRoutinesPerBot)
	}
}

func (e *RoutineLimitError) errorCode() Code {
	if e.Limit == LimitRoutinesPerBot {
		return CodeConflict
	}

	return CodeRateLimited
}

// Unwrap makes errors.Is(err, ErrRateLimited) hold for a refused run and
// errors.Is(err, ErrConflict) for a refused routine.
func (e *RoutineLimitError) Unwrap() error {
	if e.Limit == LimitRoutinesPerBot {
		return ErrConflict
	}

	return ErrRateLimited
}

// Skip returns the skip of a run this limit refused.
func (e *RoutineLimitError) Skip() RunSkip {
	return RunSkip(e.Limit)
}

// CheckRoutineCount refuses a new routine for a bot that keeps existing
// routines already, once that reaches MaxRoutinesPerBot.
func CheckRoutineCount(existing int) error {
	if existing >= MaxRoutinesPerBot {
		return &RoutineLimitError{Limit: LimitRoutinesPerBot}
	}

	return nil
}

// RunLedger is what AdmitRun weighs: the start of the routine's last run
// that started a task, zero for none, and how many runs its account's
// routines started within the RunWindow up to now. Skipped runs count in
// neither; Test runs count in both.
type RunLedger struct {
	LastStart  time.Time
	RunsInHour int
}

// AdmitRun reports whether a run of a routine may start at now, given l. A
// run within MinRunGap of the last start fails with a *RoutineLimitError
// for LimitRunGap; one past MaxRunsPerHour with one for LimitRunsPerHour.
func AdmitRun(l RunLedger, now time.Time) error {
	switch {
	case !l.LastStart.IsZero() && now.Sub(l.LastStart) < MinRunGap:
		return &RoutineLimitError{Limit: LimitRunGap}
	case l.RunsInHour >= MaxRunsPerHour:
		return &RoutineLimitError{Limit: LimitRunsPerHour}
	default:
		return nil
	}
}

// RunOutcome is how a run of a routine went.
type RunOutcome string

const (
	// RunRunning: its task has not ended.
	RunRunning RunOutcome = "running"
	// RunSucceeded: its task ended with an answer.
	RunSucceeded RunOutcome = "succeeded"
	// RunStopped: its owner stopped its task.
	RunStopped RunOutcome = "stopped"
	// RunFailed: its task failed, or the trigger's source could not be read
	// before a task started; RoutineRun.Failure says why.
	RunFailed RunOutcome = "failed"
	// RunSkipped: a trigger fired but no task started; RoutineRun.Skip says
	// why.
	RunSkipped RunOutcome = "skipped"
)

// RunSkip says why a fired trigger started no task.
type RunSkip string

const (
	// SkippedForGap: the routine started a run less than MinRunGap before.
	SkippedForGap = RunSkip(LimitRunGap)
	// SkippedForRunLimit: the account's routines started MaxRunsPerHour
	// runs within the last RunWindow.
	SkippedForRunLimit = RunSkip(LimitRunsPerHour)
	// SkippedForBudget: the owner's monthly token budget is reached.
	SkippedForBudget RunSkip = "budget"
	// SkippedForBusyBot: the bot has a task that has not ended, and a bot
	// works on one task at a time.
	SkippedForBusyBot RunSkip = "bot_busy"
	// SkippedWhilePaused: the routine is paused.
	SkippedWhilePaused RunSkip = "paused"
)

// RunFailureCause names what failed a run: the problem that failed its task,
// or, before any task, the trigger's source or its credentials.
type RunFailureCause string

const (
	RunFailedModel     RunFailureCause = RunFailureCause(ProblemModel)
	RunFailedComputer  RunFailureCause = RunFailureCause(ProblemComputer)
	RunFailedStepLimit RunFailureCause = RunFailureCause(ProblemStepLimit)
	RunFailedBudget    RunFailureCause = RunFailureCause(ProblemBudget)
	RunFailedInternal  RunFailureCause = RunFailureCause(ProblemInternal)
	// RunFailedSource: the watched page or the mailbox could not be read.
	RunFailedSource RunFailureCause = "source"
	// RunFailedCredentials: the mailbox's vault item is gone, is not a login
	// for the host, holds a password shorter than MinMaskedBytes, or the
	// server refused its sign-in.
	RunFailedCredentials RunFailureCause = "credentials"
)

// beforeTask reports whether c fails a run before its task starts.
func (c RunFailureCause) beforeTask() bool {
	return c == RunFailedSource || c == RunFailedCredentials
}

func (c RunFailureCause) known() bool {
	return c.beforeTask() || TaskProblem(c).known()
}

// RunFailure is why a run failed, and what its owner can do about it.
type RunFailure struct {
	Cause RunFailureCause `json:"cause"`
	// Fix tells the routine's owner what to do, in words a person reads.
	Fix string `json:"fix"`
}

// RoutineRun is one firing of a routine's trigger, or of its Test.
type RoutineRun struct {
	ID      RoutineRunID
	Routine RoutineID
	// Trigger is the trigger that fired, and empty for a Test.
	Trigger TriggerID
	Test    bool
	// Task is the background task the run started, and empty when it
	// started none.
	Task      TaskID
	StartedAt time.Time
	// EndedAt is zero while the run is Running.
	EndedAt time.Time
	Outcome RunOutcome
	// Failure is set exactly when Outcome is RunFailed.
	Failure *RunFailure
	// Skip is set exactly when Outcome is RunSkipped.
	Skip RunSkip
}

// Check reports whether r is a run storage may keep: a Test exactly when no
// trigger fired; a known outcome; a task for every outcome but a skip and a
// failure before the task; an end exactly when the run is not Running, no
// earlier than its start; a known failure and fix exactly for a failure;
// and a known skip exactly for a skip.
func (r RoutineRun) Check() error {
	if r.Test != (r.Trigger == "") {
		return errors.New("a run is a Test exactly when no trigger fired it")
	}

	if !slices.Contains([]RunOutcome{RunRunning, RunSucceeded, RunStopped, RunFailed, RunSkipped}, r.Outcome) {
		return fmt.Errorf("unknown run outcome %q", r.Outcome)
	}

	return errors.Join(r.checkTask(), r.checkEnd(), r.checkFailure(), r.checkSkip())
}

func (r RoutineRun) checkTask() error {
	taskless := r.Outcome == RunSkipped || r.Outcome == RunFailed && r.Failure != nil && r.Failure.Cause.beforeTask()
	if taskless != (r.Task == "") {
		return fmt.Errorf("a %s run names a task exactly when it started one", r.Outcome)
	}

	return nil
}

func (r RoutineRun) checkEnd() error {
	if (r.Outcome == RunRunning) != r.EndedAt.IsZero() || r.EndedAt.Before(r.StartedAt) && !r.EndedAt.IsZero() {
		return errors.New("a run ends exactly when it is not running, and not before it starts")
	}

	return nil
}

func (r RoutineRun) checkFailure() error {
	switch {
	case (r.Outcome == RunFailed) != (r.Failure != nil):
		return errors.New("a run carries a failure exactly when it failed")
	case r.Failure != nil && (!r.Failure.Cause.known() || r.Failure.Fix == ""):
		return fmt.Errorf("a failed run needs a known cause and a fix, not %+v", *r.Failure)
	default:
		return nil
	}
}

func (r RoutineRun) checkSkip() error {
	switch {
	case (r.Outcome == RunSkipped) != (r.Skip != ""):
		return errors.New("a run carries a skip exactly when it was skipped")
	case r.Skip != "" && !slices.Contains([]RunSkip{SkippedForGap, SkippedForRunLimit, SkippedForBudget, SkippedForBusyBot, SkippedWhilePaused}, r.Skip):
		return fmt.Errorf("unknown run skip %q", r.Skip)
	default:
		return nil
	}
}

// RunEnd is how a Running run ended.
type RunEnd struct {
	At      time.Time
	Outcome RunOutcome
	Failure *RunFailure
}

// WebhookKey is the Bearer key of a new webhook trigger, which leaves the
// server once: in the answer that made the trigger.
type WebhookKey struct {
	Trigger TriggerID
	Key     string
}

// RoutineStore keeps routines with their triggers. Each routine names a
// stored bot, and a create naming a missing one is refused with a storage
// failure, as is a routine that fails Check. A routine's limits are the
// app's to apply, through CheckRoutineCount and AdmitRun.
type RoutineStore interface {
	// CreateRoutine stores r with its triggers. It fails with ErrConflict,
	// storing nothing, when r.ID, a trigger ID or a webhook key hash is
	// taken.
	CreateRoutine(ctx context.Context, r Routine) error

	Routine(ctx context.Context, id RoutineID) (Routine, error)

	// Routines returns bot's routines, oldest first: by CreatedAt, then by
	// ID's byte order. A bot with none, stored or not, has an empty list.
	Routines(ctx context.Context, bot BotID) ([]Routine, error)

	// UpdateRoutine replaces the name, instructions, pause, UpdatedAt and
	// triggers of the stored routine r.ID with r's; its bot and CreatedAt
	// stay as created, whatever r holds. It fails with ErrConflict, changing
	// nothing, when a trigger ID or webhook key hash of r is taken by
	// another routine.
	UpdateRoutine(ctx context.Context, r Routine) error

	// DeleteRoutine deletes routine id and its triggers. Its runs stay, and
	// count in its account's RunWindow, so deleting a routine does not lift
	// MaxRunsPerHour.
	DeleteRoutine(ctx context.Context, id RoutineID) error
}

// TriggerStore is what the routines' triggers read and keep as they watch.
type TriggerStore interface {
	// AllRoutines returns every stored routine in the byte order of ID, so a
	// starting server can schedule their triggers.
	AllRoutines(ctx context.Context) ([]Routine, error)

	// RoutineByWebhookKey returns the routine and the trigger whose webhook
	// key hash is h.
	RoutineByWebhookKey(ctx context.Context, h TokenHash) (Routine, TriggerID, error)

	// SetTriggerCursor makes c the cursor of trigger id of routine.
	SetTriggerCursor(ctx context.Context, routine RoutineID, id TriggerID, c TriggerCursor) error
}

// RoutineRunStore keeps the runs of routines. Each run names a stored
// routine and, when it has one, a stored task; a create naming a missing one
// is refused with a storage failure, as is a run that fails Check.
type RoutineRunStore interface {
	// CreateRoutineRun stores r. It fails with ErrConflict when r.ID is
	// taken or another run names its task. The trigger it names need not be
	// stored, since a run outlives the triggers its routine replaces.
	CreateRoutineRun(ctx context.Context, r RoutineRun) error

	// FinishRoutineRun ends the Running run id as e says. It fails with
	// ErrConflict when the run is not Running, keeping its first end, and
	// with a storage failure when the run it would make fails Check.
	FinishRoutineRun(ctx context.Context, id RoutineRunID, e RunEnd) error

	// RoutineRuns returns up to limit of routine's runs, newest first: by
	// StartedAt, then by ID's byte order, both descending; none when limit
	// is not positive.
	RoutineRuns(ctx context.Context, routine RoutineID, limit int) ([]RoutineRun, error)

	// RoutineRunByTask returns the run that started task, so the end of a
	// background task ends its run.
	RoutineRunByTask(ctx context.Context, task TaskID) (RoutineRun, error)

	// RunLedger returns the RunLedger of routine at now: its last run that
	// started a task, and the runs that started a task of every routine of
	// its bot's owner, deleted routines' included, from the RunWindow
	// before now on, its start included, so a run that starts at now counts
	// for the next one at the same instant, and a run stamped after now, as
	// by a clock since set back, counts until the window passes it. Read in
	// the transaction that creates
	// the next run, it keeps two runs from both passing AdmitRun on one
	// ledger.
	RunLedger(ctx context.Context, routine RoutineID, now time.Time) (RunLedger, error)
}

// Routines is how a bot's owner manages its routines. A bot, routine or run
// that is not p's fails as an unknown one does, with ErrNotFound; an
// archived bot's routines are read but not changed, which fails with
// ErrConflict. A schedule rule the scheduler cannot read fails with an
// *InvalidError for trigger.rule; an email trigger whose mailbox item is not
// a login of p's that lists https://<host>, or holds a password shorter than
// MinMaskedBytes, with one for trigger.mailbox_item. On a server without its vault identity, a routine
// with an email trigger fails with ErrUnavailable.
type Routines interface {
	// ListRoutines returns the routines of p's bot, oldest first.
	ListRoutines(ctx context.Context, p Principal, bot BotID) ([]Routine, error)

	// CreateRoutine makes a routine of p's bot. A bot that keeps
	// MaxRoutinesPerBot routines fails with a *RoutineLimitError. The keys
	// of its webhook triggers come back once, here.
	CreateRoutine(ctx context.Context, p Principal, bot BotID, in RoutineInput) (Routine, []WebhookKey, error)

	// UpdateRoutine replaces p's routine with in. A trigger in names by ID
	// keeps its key and cursor, and a trigger ID the routine lacks fails
	// with an *InvalidError for trigger.id. The keys of new webhook triggers
	// come back once, here.
	UpdateRoutine(ctx context.Context, p Principal, id RoutineID, in RoutineInput) (Routine, []WebhookKey, error)

	// DeleteRoutine deletes p's routine with its triggers, and its history
	// leaves p's view. A run under way goes on to its end.
	DeleteRoutine(ctx context.Context, p Principal, id RoutineID) error
}

// RoutineRuns is how routines run on demand and how their owner reads what
// they did. A routine or run that is not p's fails as for Routines.
type RoutineRuns interface {
	// TestRoutine runs p's routine now, paused or not, as a run marked
	// Test, which counts against AdmitRun as any run does. A run AdmitRun
	// refuses fails with its *RoutineLimitError, a bot with a task that has
	// not ended with ErrConflict, and a reached budget with ErrConflict; a
	// refused Test leaves no run.
	TestRoutine(ctx context.Context, p Principal, id RoutineID) (RoutineRun, error)

	// RoutineHistory returns up to limit of p's routine's runs, newest
	// first.
	RoutineHistory(ctx context.Context, p Principal, id RoutineID, limit int) ([]RoutineRun, error)

	// FireWebhook fires webhook trigger id when key is its key, passing body
	// to the run as untrusted content. An unknown trigger and a wrong key
	// both fail with ErrUnauthenticated. A fired trigger that starts no task
	// returns its skipped run.
	FireWebhook(ctx context.Context, id TriggerID, key string, body []byte) (RoutineRun, error)
}
