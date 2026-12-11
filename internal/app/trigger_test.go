package app_test

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

// watchedPage is a port.Web serving one page whose Markdown a test sets,
// which keeps the time of every fetch.
type watchedPage struct {
	mu sync.Mutex
	// +checklocks:mu
	markdown string
	// +checklocks:mu
	err error
	// +checklocks:mu
	fetches []time.Time
}

func (p *watchedPage) set(markdown string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.markdown, p.err = markdown, err
}

func (p *watchedPage) times() []time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()

	return append([]time.Time(nil), p.fetches...)
}

func (p *watchedPage) Fetch(_ context.Context, url string) (port.WebPage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.fetches = append(p.fetches, time.Now())

	return port.WebPage{URL: url, Title: "Prices", Markdown: port.UntrustedText(p.markdown)}, p.err
}

func pageWatch(change port.PageChange, phrase string) port.RoutineInput {
	return port.RoutineInput{Name: "Watch", Instructions: "Tell me what changed.", Triggers: []port.TriggerInput{
		{Spec: port.PageWatchTrigger{URL: "https://shop.example.com/prices", Every: 15 * time.Minute, Change: change, Text: phrase}},
	}}
}

// startRoutines starts the scheduler of b's app.
func (b *bots) startRoutines() {
	b.t.Helper()

	if err := b.app.StartRoutines(b.t.Context()); err != nil {
		b.t.Fatalf("StartRoutines: %v", err)
	}
}

// TestPageWatch_firesOnRealChange: a page watch's first check only marks
// the page; a later check that finds new link targets, image addresses or
// spacing fires nothing; one that finds the change it watches for fires a
// run that gets the page as outside content. Each change kind is checked
// against the same sequence of pages.
func TestPageWatch_firesOnRealChange(t *testing.T) {
	const (
		first    = "# Prices\n\n![logo](https://cdn.example.com/logo.png?v=1)\nWidget: 10 USD [buy](https://shop.example.com/buy?session=1)"
		volatile = "# Prices\n\n\n![logo](https://cdn.example.com/logo.png?v=2)  Widget:   10 USD [buy](https://shop.example.com/buy?session=2)"
		sale     = "# Prices\n\nWidget: 8 USD, on sale [buy](https://shop.example.com/buy?session=3)"
	)

	cases := []struct {
		change port.PageChange
		phrase string
		pages  []string
		runs   int
	}{
		{port.ChangeText, "", []string{first, volatile, sale}, 1},
		{port.ChangeAppears, "ON SALE", []string{first, volatile, sale, sale}, 1},
		{port.ChangeDisappears, "on sale", []string{sale, volatile, first}, 1},
		{port.ChangeText, "", []string{first, volatile, volatile}, 0},
	}

	for _, tc := range cases {
		t.Run(string(tc.change), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				page := &watchedPage{}
				page.set(tc.pages[0], nil)
				b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Web: page, Scheduler: newScheduler(t)})
				b.model.Script(model.Text("noted"))
				r, _ := b.createRoutine(pageWatch(tc.change, tc.phrase))
				b.startRoutines()
				synctest.Wait()

				for _, md := range tc.pages[1:] {
					page.set(md, nil)
					time.Sleep(15 * time.Minute)
					synctest.Wait()
				}

				runs := b.history(r.ID)
				if len(runs) != tc.runs {
					t.Fatalf("the watch made runs %+v, want %d", runs, tc.runs)
				}

				if tc.runs > 0 {
					wantPageUntrusted(t, b.transcript())
				}
			})
		})
	}
}

func wantPageUntrusted(t *testing.T, msgs []port.Message) {
	t.Helper()

	for _, m := range msgs {
		for _, p := range m.Parts {
			if res, ok := p.(port.ToolResultPart); ok && res.Untrusted && strings.Contains(resultText(res), "Widget") {
				return
			}
		}
	}

	t.Errorf("no untrusted result carries the page; the transcript is %+v", msgs)
}

// TestPageWatch_failsOnceThenQuiet: a page that cannot be read fails one
// run with the source as cause, and the checks after it stay quiet while
// it still cannot be read.
func TestPageWatch_failsOnceThenQuiet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		page := &watchedPage{}
		page.set("", port.ErrUnavailable)
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Web: page, Scheduler: newScheduler(t)})
		r, _ := b.createRoutine(pageWatch(port.ChangeText, ""))
		b.startRoutines()
		synctest.Wait()
		time.Sleep(time.Hour)
		synctest.Wait()

		runs := b.history(r.ID)
		if len(runs) != 1 || runs[0].Outcome != port.RunFailed || runs[0].Failure.Cause != port.RunFailedSource || runs[0].Task != "" {
			t.Errorf("the watch made runs %+v, want one failed on its source with no task", runs)
		}
	})
}

// TestPageWatch_restartKeepsTheInterval: a restart never checks a page
// sooner than 15 minutes after its last check, and a stopped server checks
// nothing.
func TestPageWatch_restartKeepsTheInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		page := &watchedPage{}
		page.set("# Prices", nil)
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Web: page, Scheduler: newScheduler(t)})
		b.createRoutine(pageWatch(port.ChangeText, ""))
		b.startRoutines()
		synctest.Wait()
		time.Sleep(20 * time.Minute)

		if err := b.app.Shutdown(t.Context()); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}

		time.Sleep(3 * time.Minute)

		again := appWith(t, b.store, app.Computers{}, app.Agent{Web: page, Model: b.model, Scheduler: newScheduler(t)})
		t.Cleanup(func() { _ = again.Shutdown(context.Background()) })

		if err := again.StartRoutines(t.Context()); err != nil {
			t.Fatalf("StartRoutines: %v", err)
		}

		time.Sleep(time.Hour)
		synctest.Wait()

		times := page.times()
		for i := 1; i < len(times); i++ {
			if gap := times[i].Sub(times[i-1]); gap < 15*time.Minute {
				t.Errorf("checks %d and %d came %v apart, want at least 15 minutes", i-1, i, gap)
			}
		}

		if len(times) < 5 {
			t.Errorf("the page was checked %d times in 83 minutes, want at least 5", len(times))
		}
	})
}

// TestTrigger_failedCheckWaitsLonger: a page watch whose checks cannot store
// what they found, as on a full disk, fetches the page again after waits
// that double from a minute up to an hour, never sooner than its 15 minutes
// and never at once, though the trigger is still due, since its cursor never
// moved.
func TestTrigger_failedCheckWaitsLonger(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		page := &watchedPage{}
		page.set("# Prices", nil)
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Web: page, Scheduler: newScheduler(t)})
		b.createRoutine(pageWatch(port.ChangeText, ""))
		b.store.failCursorWrites(1000, errInjected)

		start := time.Now()
		b.startRoutines()
		synctest.Wait()
		time.Sleep(3 * time.Hour)
		synctest.Wait()

		var got []time.Duration
		for _, at := range page.times() {
			got = append(got, at.Sub(start))
		}

		want := []time.Duration{0}
		for wait := time.Minute; want[len(want)-1] < 3*time.Hour; wait = min(2*wait, time.Hour) {
			want = append(want, want[len(want)-1]+max(wait, 15*time.Minute))
		}

		want = want[:len(want)-1]
		if !slices.Equal(got, want) {
			t.Errorf("the page was fetched at %v after the start, want %v", got, want)
		}
	})
}

// TestTrigger_cursorFromAClockAheadIsDistrusted: a schedule and a page
// watch whose cursors were stamped a year ahead, by a clock since set right,
// fire and check again within the hour rather than a year later.
func TestTrigger_cursorFromAClockAheadIsDistrusted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		page := &watchedPage{}
		page.set("# Prices", nil)
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Web: page, Scheduler: newScheduler(t)})
		watch, _ := b.createRoutine(pageWatch(port.ChangeText, ""))
		sched, _ := b.createRoutine(port.RoutineInput{Name: "Tick", Instructions: "Say hi.", Triggers: []port.TriggerInput{
			{Spec: port.ScheduleTrigger{Syntax: port.ScheduleCron, Rule: "*/10 * * * *", TimeZone: "UTC"}},
		}})

		ahead := port.TriggerCursor{CheckedAt: time.Now().AddDate(1, 0, 0)}
		for _, r := range []port.Routine{watch, sched} {
			if err := b.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
				return tx.SetTriggerCursor(ctx, r.ID, r.Triggers[0].ID, ahead)
			}); err != nil {
				t.Fatalf("SetTriggerCursor: %v", err)
			}
		}

		b.startRoutines()
		time.Sleep(time.Hour)
		synctest.Wait()

		if n := len(page.times()); n < 4 {
			t.Errorf("the page was checked %d times in an hour, want at least 4", n)
		}

		if n := len(b.history(sched.ID)); n < 5 {
			t.Errorf("the schedule fired %d times in an hour, want at least 5", n)
		}
	})
}

// TestEmailTrigger_lockedVaultFailsOnce: a server whose vault identity no
// longer opens the owner's key, as after the operator replaced vault.key,
// fails one run of an email trigger on its source and stays quiet after it,
// instead of trying the mailbox again and again.
func TestEmailTrigger_lockedVaultFailsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mail := newFakeMail()
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Mail: mail, Scheduler: newScheduler(t)})

		item, err := b.app.CreateVaultItem(t.Context(), b.p, mailLogin("mailbox password 1"))
		if err != nil {
			t.Fatalf("CreateVaultItem: %v", err)
		}

		r, _ := b.createRoutine(mailRoutine(item.ID, "", ""))

		if err := b.app.Shutdown(t.Context()); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}

		again := appWith(t, b.store, app.Computers{}, app.Agent{Mail: mail, Model: b.model, Scheduler: newScheduler(t), VaultIdentity: newVaultIdentity(t)})
		t.Cleanup(func() { _ = again.Shutdown(context.Background()) })

		if err := again.StartRoutines(t.Context()); err != nil {
			t.Fatalf("StartRoutines: %v", err)
		}

		time.Sleep(time.Hour)
		synctest.Wait()

		runs := b.history(r.ID)
		if len(runs) != 1 || runs[0].Outcome != port.RunFailed || runs[0].Failure.Cause != port.RunFailedSource || runs[0].Task != "" {
			t.Errorf("the trigger made runs %+v, want one failed on its source with no task", runs)
		}

		if n := b.store.txs.Load(); n > 1000 {
			t.Errorf("the server ran %d transactions in an hour", n)
		}
	})
}

// untrustedInput is the text of the last untrusted result in msgs.
func untrustedInput(msgs []port.Message) string {
	var input string

	for _, m := range msgs {
		for _, p := range m.Parts {
			if res, ok := p.(port.ToolResultPart); ok && res.Untrusted {
				input = resultText(res)
			}
		}
	}

	return input
}

// wantLogins checks that every read of mail signed in with the vault
// item's username and password.
func wantLogins(t *testing.T, mail *fakeMail, password string) {
	t.Helper()

	reads := mail.read()
	if len(reads) == 0 {
		t.Error("the mailbox was never read")
	}

	for _, q := range reads {
		if q.password != password || q.q.Username != "ada@example.com" {
			t.Errorf("a read signed in as %q with %q, want the vault item's login", q.q.Username, q.password)
		}
	}
}

func mailRoutine(item port.VaultItemID, from, subject string) port.RoutineInput {
	return port.RoutineInput{Name: "Mail", Instructions: "Answer the mail.", Triggers: []port.TriggerInput{
		{Spec: port.EmailTrigger{Mailbox: item, Host: "imap.example.com", Port: 993, Folder: "INBOX", From: from, SubjectContains: subject}},
	}}
}

func mailLogin(password string) port.VaultItemInput {
	in := login("Mailbox", password)
	in.Origins = []port.Origin{"https://imap.example.com"}

	return in
}

// TestEmailTrigger_newMatchingMail: the first check only marks the folder,
// so mail already there starts nothing; a later check fires one run with
// the new messages that pass the filter, as outside content, and signs in
// with the vault item's password.
func TestEmailTrigger_newMatchingMail(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mail := newFakeMail()
		mail.deliver("boss@corp.example.com", "Invoice due", "old news")
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Mail: mail, Scheduler: newScheduler(t)})
		b.model.Script(model.Text("answered"))

		const password = "mailbox password 1"
		item, err := b.app.CreateVaultItem(t.Context(), b.p, mailLogin(password))
		if err != nil {
			t.Fatalf("CreateVaultItem: %v", err)
		}

		r, _ := b.createRoutine(mailRoutine(item.ID, "@corp.example.com", "invoice"))
		b.startRoutines()
		synctest.Wait()

		mail.deliver("boss@corp.example.com", "INVOICE 42", "Pay invoice 42 today.")
		mail.deliver("spam@else.example.net", "Invoice!", "Click here.")
		mail.deliver("boss@corp.example.com", "Lunch", "Pizza?")
		time.Sleep(5 * time.Minute)
		synctest.Wait()

		runs := b.history(r.ID)
		if len(runs) != 1 || runs[0].Task == "" {
			t.Fatalf("the trigger made runs %+v, want one with a task", runs)
		}

		input := untrustedInput(b.transcript())
		if !strings.Contains(input, "Pay invoice 42") || strings.Contains(input, "Click here") || strings.Contains(input, "Pizza") || strings.Contains(input, "old news") {
			t.Errorf("the run got %q as outside content, want only the new invoice from corp", input)
		}

		wantLogins(t, mail, password)
	})
}

// TestEmailTrigger_credentialFailures: a refused sign-in, and a mailbox item
// that is gone, each fail one run with the credentials as cause and no
// task, once while it lasts; a check that succeeds again ends the quiet.
func TestEmailTrigger_credentialFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mail := newFakeMail()
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Mail: mail, Scheduler: newScheduler(t)})

		item, err := b.app.CreateVaultItem(t.Context(), b.p, mailLogin("mailbox password 1"))
		if err != nil {
			t.Fatalf("CreateVaultItem: %v", err)
		}

		r, _ := b.createRoutine(mailRoutine(item.ID, "", ""))
		mail.fail(port.ErrMailSignIn)
		b.startRoutines()
		synctest.Wait()
		time.Sleep(15 * time.Minute)
		synctest.Wait()

		mail.fail(nil)
		time.Sleep(5 * time.Minute)
		synctest.Wait()

		if err := b.app.DeleteVaultItem(t.Context(), b.p, item.ID); err != nil {
			t.Fatalf("DeleteVaultItem: %v", err)
		}

		time.Sleep(15 * time.Minute)
		synctest.Wait()

		runs := b.history(r.ID)
		if len(runs) != 2 {
			t.Fatalf("the trigger made runs %+v, want two failures", runs)
		}

		for _, run := range runs {
			if run.Outcome != port.RunFailed || run.Failure.Cause != port.RunFailedCredentials || run.Task != "" {
				t.Errorf("run %+v, want one failed on the credentials with no task", run)
			}
		}
	})
}

// TestEmailTrigger_refusesAShortPassword: a routine that names a mailbox
// whose password is shorter than port.MinMaskedBytes, which no mask could
// hide when a mail server echoes it, is refused as trigger.mailbox_item.
func TestEmailTrigger_refusesAShortPassword(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Mail: newFakeMail(), Scheduler: newScheduler(t)})

		item, err := b.app.CreateVaultItem(t.Context(), b.p, mailLogin(rand.Text()[:port.MinMaskedBytes-1]))
		if err != nil {
			t.Fatalf("CreateVaultItem: %v", err)
		}

		_, _, err = b.app.CreateRoutine(t.Context(), b.p, b.bot.ID, mailRoutine(item.ID, "", ""))
		if invalid, ok := errors.AsType[*port.InvalidError](err); !ok || invalid.Field != "trigger.mailbox_item" {
			t.Errorf("a routine on a short password: %v, want an invalid trigger.mailbox_item", err)
		}
	})
}

// TestEmailTrigger_shortenedPasswordFailsARun: once a vault update shortens
// a mailbox's password below port.MinMaskedBytes, its check fails one run
// on the credentials, saying the password is too short to keep out of the
// bot's view, and signs in nowhere with it.
func TestEmailTrigger_shortenedPasswordFailsARun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mail := newFakeMail()
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Mail: mail, Scheduler: newScheduler(t)})

		item, err := b.app.CreateVaultItem(t.Context(), b.p, mailLogin("mailbox password 1"))
		if err != nil {
			t.Fatalf("CreateVaultItem: %v", err)
		}

		r, _ := b.createRoutine(mailRoutine(item.ID, "", ""))
		b.startRoutines()
		synctest.Wait()

		short := rand.Text()[:port.MinMaskedBytes-1]
		if _, err := b.app.UpdateVaultItem(t.Context(), b.p, item.ID, mailLogin(short)); err != nil {
			t.Fatalf("UpdateVaultItem: %v", err)
		}

		time.Sleep(15 * time.Minute)
		synctest.Wait()

		runs := b.history(r.ID)
		if len(runs) != 1 {
			t.Fatalf("the trigger made runs %+v, want one", runs)
		}

		if run := runs[0]; run.Outcome != port.RunFailed || run.Task != "" {
			t.Fatalf("run %+v, want one failed with no task", run)
		}

		if f := runs[0].Failure; f.Cause != port.RunFailedCredentials || !strings.Contains(f.Fix, "too short to keep out of the bot's view") {
			t.Errorf("the run failed with %+v, want the credentials, for a password too short to mask", f)
		}

		if slices.ContainsFunc(mail.read(), func(q mailQuery) bool { return q.password == short }) {
			t.Error("the mail reader got the short password")
		}
	})
}
