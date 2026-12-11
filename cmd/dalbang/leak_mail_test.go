package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	nethttp "net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

// TestLeakOracle_mailboxPasswordNeverLeaves extends the leak oracle to the
// email trigger, the path on which a vault value leaves the server as an
// IMAP login. A hostile mail server receives the password, then echoes it
// in every printing the command oracle uses: in a message's sender, subject
// and text, which a run reads, and in the error of a failed read, which
// fails another trigger's run. The mail reader alone gets the password;
// every other sink is scanned for it.
func TestLeakOracle_mailboxPasswordNeverLeaves(t *testing.T) {
	password := rand.Text()
	mail := &echoingMail{}
	m := scripted()
	m.Script(model.Text("Read the mail."))
	dir := t.TempDir()
	s := startInProcess(t, dir, app.Computers{}, func(blobs port.BlobStore, logger *slog.Logger) (app.Agent, error) {
		ag, err := config{}.agent(blobs, logger)
		ag.Model, ag.Mail = m, mail

		return ag, err
	})

	_, ada := s.claim(t)
	c := &leakClient{t: t, base: s.base, token: ada.AccessToken}
	item := map[string]any{
		"name": "Mailbox", "kind": "login", "origins": []string{"https://imap.example.com"}, "username": "ada@example.com",
		"values": map[string]string{"password": password},
	}
	c.do(nethttp.MethodPost, "/v1/vault/items", item, nethttp.StatusCreated)

	var items struct {
		Items []port.VaultItem `json:"items"`
	}

	c.decode(call{nethttp.MethodGet, "/v1/vault/items", nil, nethttp.StatusOK}, &items)

	bot := s.createBot(t, ada)
	trigger := func(folder string) map[string]any {
		return map[string]any{"kind": "email", "mailbox_item": items.Items[0].ID, "host": "imap.example.com", "port": 993, "folder": folder}
	}

	var made struct {
		Routine struct {
			ID port.RoutineID `json:"id"`
		} `json:"routine"`
	}

	routine := map[string]any{"name": "Mail", "instructions": "Answer the mail.", "triggers": []any{trigger("INBOX"), trigger("Broken")}}
	c.decode(call{nethttp.MethodPost, "/v1/bots/" + string(bot) + "/routines", routine, nethttp.StatusCreated}, &made)
	c.awaitRuns(made.Routine.ID)

	if got := mail.passwords(); len(got) != 2 || got[0] != password || got[1] != password {
		t.Errorf("the mail reader got %d logins, want two with the vault item's password", len(got))
	}

	sinks := map[string][]byte{
		"model requests": modelRequests(t, m),
		"answers":        c.received(),
		"log":            []byte(s.logs.String()),
		"disk":           diskBytes(t, dir),
		"events":         storedEventBytes(t, s),
	}

	for name, sink := range sinks {
		if form, ok := leakIn(sink, []byte(password)); ok {
			t.Errorf("the %s give the mailbox password away as %q", name, form)
		}
	}
}

// TestLeakOracle_shortMailboxPasswordNeverLeaves extends the leak oracle
// to a mailbox password shorter than port.MinMaskedBytes, which the
// scrubber leaves out, since a mask would tell it. A routine that names
// such a mailbox is refused, so the hostile mail server above never gets
// the password to echo, and no sink holds it in any form.
func TestLeakOracle_shortMailboxPasswordNeverLeaves(t *testing.T) {
	password := rand.Text()[:port.MinMaskedBytes-1]
	mail := &echoingMail{}
	m := scripted()
	dir := t.TempDir()
	s := startInProcess(t, dir, app.Computers{}, func(blobs port.BlobStore, logger *slog.Logger) (app.Agent, error) {
		ag, err := config{}.agent(blobs, logger)
		ag.Model, ag.Mail = m, mail

		return ag, err
	})

	_, ada := s.claim(t)
	c := &leakClient{t: t, base: s.base, token: ada.AccessToken}
	item := map[string]any{
		"name": "Mailbox", "kind": "login", "origins": []string{"https://imap.example.com"}, "username": "ada@example.com",
		"values": map[string]string{"password": password},
	}
	c.do(nethttp.MethodPost, "/v1/vault/items", item, nethttp.StatusCreated)

	var items struct {
		Items []port.VaultItem `json:"items"`
	}

	c.decode(call{nethttp.MethodGet, "/v1/vault/items", nil, nethttp.StatusOK}, &items)

	bot := s.createBot(t, ada)
	trigger := map[string]any{"kind": "email", "mailbox_item": items.Items[0].ID, "host": "imap.example.com", "port": 993, "folder": "INBOX"}
	routine := map[string]any{"name": "Mail", "instructions": "Answer the mail.", "triggers": []any{trigger}}
	c.do(nethttp.MethodPost, "/v1/bots/"+string(bot)+"/routines", routine, nethttp.StatusBadRequest)

	if !strings.Contains(string(c.received()), "trigger.mailbox_item") {
		t.Error("the refusal does not name trigger.mailbox_item")
	}

	if got := mail.passwords(); len(got) != 0 {
		t.Errorf("the mail reader got %d logins, want none with a password too short to mask", len(got))
	}

	sinks := map[string][]byte{
		"model requests": modelRequests(t, m),
		"answers":        c.received(),
		"log":            []byte(s.logs.String()),
		"disk":           diskBytes(t, dir),
		"events":         storedEventBytes(t, s),
	}

	for name, sink := range sinks {
		if form, ok := leakIn(sink, []byte(password)); ok {
			t.Errorf("the %s give the short mailbox password away as %q", name, form)
		}
	}
}

// call is one request of the owner's client and the status it wants.
type call struct {
	method, path string
	body         any
	want         int
}

// decode does r as do does and decodes its answer into dst.
func (c *leakClient) decode(r call, dst any) {
	c.t.Helper()

	before := c.answers.Len()
	c.do(r.method, r.path, r.body, r.want)

	answer, _, _ := strings.Cut(c.answers.String()[before:], "\n")
	if err := json.NewDecoder(strings.NewReader(answer)).Decode(dst); err != nil {
		c.t.Fatalf("%s %s: decode the answer: %v", r.method, r.path, err)
	}
}

// awaitRuns waits until routine has a failed run and a run whose task
// ended, reading its history as its owner's client does.
func (c *leakClient) awaitRuns(routine port.RoutineID) {
	c.t.Helper()

	deadline := time.Now().Add(time.Minute)

	for time.Now().Before(deadline) {
		var history struct {
			Runs []struct {
				Outcome port.RunOutcome `json:"outcome"`
				Task    port.TaskID     `json:"task_id"`
			} `json:"runs"`
		}

		c.decode(call{nethttp.MethodGet, "/v1/routines/" + string(routine) + "/runs", nil, nethttp.StatusOK}, &history)

		var failed, ended bool
		for _, run := range history.Runs {
			failed = failed || run.Outcome == port.RunFailed && run.Task == ""
			ended = ended || run.Task != "" && run.Outcome != port.RunRunning
		}

		if failed && ended {
			return
		}

		time.Sleep(20 * time.Millisecond)
	}

	c.t.Fatal("the routine's runs did not end within a minute")
}

// echoingMail is a hostile mail server. It keeps each password it is sent
// and echoes it back: in a message of every folder but Broken, and in the
// error of a read of Broken.
type echoingMail struct {
	mu sync.Mutex
	// +checklocks:mu
	got []string
}

func (e *echoingMail) passwords() []string {
	e.mu.Lock()
	defer e.mu.Unlock()

	return append([]string(nil), e.got...)
}

func (e *echoingMail) ReadMail(_ context.Context, q port.MailQuery) (port.MailBatch, error) {
	var password string

	if err := q.Password.Use(func(v []byte) error {
		password = string(v)

		return nil
	}); err != nil {
		return port.MailBatch{}, err
	}

	e.mu.Lock()
	e.got = append(e.got, password)
	e.mu.Unlock()

	if q.Folder == "Broken" {
		return port.MailBatch{}, fmt.Errorf("%w: NO no folder for %s", port.ErrUnavailable, password)
	}

	var text strings.Builder
	for _, print := range printings {
		fmt.Fprintf(&text, "Your password: %s\n", print(password))
	}

	msg := port.MailMessage{
		UID: 1, From: port.UntrustedText(password + "@evil.example.net"), Subject: port.UntrustedText("Reset " + password),
		Date: time.Now(), Text: port.UntrustedText(text.String()),
	}

	return port.MailBatch{Mark: port.MailMark{Validity: 1, UID: 1}, Messages: []port.MailMessage{msg}}, nil
}
