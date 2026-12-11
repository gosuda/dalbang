package app_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/go-co-op/gocron/v2"

	"gosuda.org/dalbang/internal/port"
)

// newScheduler returns a scheduler for an app's routines, which the app's
// Shutdown shuts down.
func newScheduler(t *testing.T) gocron.Scheduler {
	t.Helper()

	s, err := gocron.NewScheduler(gocron.WithLocation(time.UTC))
	if err != nil {
		t.Fatalf("NewScheduler: %v", err)
	}

	return s
}

// fakeMail is a port.Mail whose folders, all of one UIDVALIDITY, a test
// fills. It keeps each query, with the password it carried, and answers as
// the port says: a zero or stale mark gets the folder's mark and no
// message.
type fakeMail struct {
	mu sync.Mutex
	// +checklocks:mu
	validity uint32
	// +checklocks:mu
	folders map[string][]port.MailMessage
	// +checklocks:mu
	err error
	// +checklocks:mu
	queries []mailQuery
}

type mailQuery struct {
	q        port.MailQuery
	password string
	at       time.Time
}

func newFakeMail() *fakeMail { return &fakeMail{validity: 7, folders: map[string][]port.MailMessage{}} }

// deliver adds a message to INBOX.
func (m *fakeMail) deliver(from, subject, text string) {
	m.deliverTo("INBOX", from, subject, text)
}

// deliverTo adds a message to folder.
func (m *fakeMail) deliverTo(folder, from, subject, text string) {
	m.add(folder, port.MailMessage{From: port.UntrustedText(from), Subject: port.UntrustedText(subject), Date: time.Now(), Text: port.UntrustedText(text)})
}

// deliverWithID adds a message with a Message-ID header to INBOX.
func (m *fakeMail) deliverWithID(from, subject, messageID, text string) {
	m.add("INBOX", port.MailMessage{
		From: port.UntrustedText(from), Subject: port.UntrustedText(subject), MessageID: messageID, Date: time.Now(), Text: port.UntrustedText(text),
	})
}

// add gives msg the next UID of folder and adds it there.
func (m *fakeMail) add(folder string, msg port.MailMessage) {
	m.mu.Lock()
	defer m.mu.Unlock()

	msg.UID = uint32(len(m.folders[folder]) + 1)
	m.folders[folder] = append(m.folders[folder], msg)
}

// fail makes every read fail with err; nil lets them through again.
func (m *fakeMail) fail(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.err = err
}

func (m *fakeMail) read() []mailQuery {
	m.mu.Lock()
	defer m.mu.Unlock()

	return slices.Clone(m.queries)
}

func (m *fakeMail) ReadMail(_ context.Context, q port.MailQuery) (port.MailBatch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var password string
	_ = q.Password.Use(func(v []byte) error {
		password = string(v)

		return nil
	})

	m.queries = append(m.queries, mailQuery{q: q, password: password, at: time.Now()})

	if m.err != nil {
		return port.MailBatch{}, m.err
	}

	messages := m.folders[q.Folder]

	top := port.MailMark{Validity: m.validity, UID: uint32(len(messages))}
	if q.After.Validity != m.validity {
		return port.MailBatch{Mark: top}, nil
	}

	batch := port.MailBatch{Mark: q.After}
	for _, msg := range messages {
		if msg.UID > q.After.UID && len(batch.Messages) < q.Max {
			batch.Messages = append(batch.Messages, msg)
			batch.Mark.UID = msg.UID
		}
	}

	return batch, nil
}

// webhookOnly is routine input with one new webhook trigger.
func webhookOnly(name string) port.RoutineInput {
	return port.RoutineInput{Name: name, Instructions: "Read what came in and act on it.", Triggers: []port.TriggerInput{{Spec: port.WebhookTrigger{}}}}
}

// createRoutine makes a routine of the rig's bot from in and returns it with
// the keys of its webhooks.
func (b *bots) createRoutine(in port.RoutineInput) (port.Routine, []port.WebhookKey) {
	b.t.Helper()

	return b.createRoutineOf(b.bot.ID, in)
}

func (b *bots) createRoutineOf(bot port.BotID, in port.RoutineInput) (port.Routine, []port.WebhookKey) {
	b.t.Helper()

	r, keys, err := b.app.CreateRoutine(b.t.Context(), b.p, bot, in)
	if err != nil {
		b.t.Fatalf("CreateRoutine %s: %v", in.Name, err)
	}

	return r, keys
}

// fire fires the webhook key opens with body and returns its run.
func (b *bots) fire(key port.WebhookKey, body string) port.RoutineRun {
	b.t.Helper()

	run, err := b.app.FireWebhook(b.t.Context(), key.Trigger, key.Key, []byte(body))
	if err != nil {
		b.t.Fatalf("FireWebhook: %v", err)
	}

	return run
}

// history returns every run of routine, newest first.
func (b *bots) history(routine port.RoutineID) []port.RoutineRun {
	b.t.Helper()

	runs, err := b.app.RoutineHistory(b.t.Context(), b.p, routine, 1000)
	if err != nil {
		b.t.Fatalf("RoutineHistory: %v", err)
	}

	return runs
}

// routine returns routine as stored.
func (b *bots) routine(id port.RoutineID) port.Routine {
	b.t.Helper()

	var r port.Routine

	b.read(func(ctx context.Context, tx port.RepoTx) error {
		var err error

		r, err = tx.Routine(ctx, id)

		return err
	})

	return r
}

// pauses returns the routine.pause_changed events of routine, in order.
func (b *bots) pauses(routine port.RoutineID) []port.PauseCause {
	var out []port.PauseCause

	for _, p := range payloads[port.RoutinePauseChanged](b.rig, port.KindRoutinePauseChanged) {
		if p.Routine == routine {
			out = append(out, p.Paused)
		}
	}

	return out
}

func wantSkipped(t *testing.T, run port.RoutineRun, skip port.RunSkip) {
	t.Helper()

	if run.Outcome != port.RunSkipped || run.Skip != skip || run.Task != "" {
		t.Errorf("the run is %+v, want one skipped for %s with no task", run, skip)
	}
}

func wantRunning(t *testing.T, run port.RoutineRun) {
	t.Helper()

	if run.Outcome != port.RunRunning || run.Task == "" {
		t.Errorf("the run is %+v, want one running a task", run)
	}
}
