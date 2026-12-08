package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"image"
	"log/slog"
	nethttp "net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/dal"
	"gosuda.org/dalbang/internal/fake/computer"
	httpin "gosuda.org/dalbang/internal/in/http"
	"gosuda.org/dalbang/internal/out/rfb"
	"gosuda.org/dalbang/internal/port"
)

// TestServer_stopHibernatesComputers: a stop hibernates each Ready computer
// before storage closes, so the computer comes back with its windows open,
// and its record says Hibernated rather than Ready for a computer that no
// longer runs.
func TestServer_stopHibernatesComputers(t *testing.T) {
	dir := t.TempDir()
	host := computer.NewHost(testDesktop(), nil)
	s := startInProcess(t, dir, app.Computers{Host: host, Screens: rfb.Dialer{}})
	_, admin := s.claim(t)
	owner := s.me(t, admin).ID

	if got := decodeAnswer[computerBody](t, s.expect(t, post("/v1/computer/wake", nil).as(admin.AccessToken), nethttp.StatusOK)); got.State != "ready" {
		t.Fatalf("wake: %+v, want ready", got)
	}

	if err := s.stop(t); err != nil {
		t.Fatalf("stop: %v", err)
	}

	if _, running := host.Running(owner); running {
		t.Error("the computer still runs after the server stopped")
	}

	rec, events := stored(t, dir, owner)
	if rec.Status.State != port.StateHibernated || rec.Checkpoint == "" {
		t.Errorf("record after the stop: %+v, want hibernated with a checkpoint", rec)
	}

	if changes := stateChanges(t, events); len(changes) == 0 || changes[len(changes)-1].Cause != port.CauseShutdown {
		t.Errorf("state changes %+v, want the last one caused by the shutdown", changes)
	}
}

// TestServer_startSettlesComputers: a computer that was Ready when its
// server died does not run once the server starts again, so the start
// records it Failed before any client asks, rather than show it Ready.
func TestServer_startSettlesComputers(t *testing.T) {
	dir := t.TempDir()
	owner := port.AccountID("ada")

	seed, err := dal.Open(filepath.Join(dir, "dalbang.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	err = seed.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		acc := port.Account{ID: owner, Email: "ada@example.com", Name: "Ada", Role: port.RoleAdmin, CreatedAt: time.Now()}
		if err := tx.CreateAccount(ctx, acc, "$argon2id$v=19$m=19456,t=2,p=1$c29tZXNhbHQ$c29tZWhhc2g"); err != nil {
			return err
		}

		return tx.PutComputer(ctx, port.ComputerRecord{Owner: owner, Status: port.ComputerStatus{State: port.StateReady, Since: time.Now()}})
	})
	if err := errors.Join(err, seed.Close()); err != nil {
		t.Fatal(err)
	}

	s := startInProcess(t, dir, app.Computers{})

	if rec := s.record(t, owner); rec.Status.State != port.StateFailed || rec.Status.Failure == nil || rec.Status.Failure.Cause != port.FailedRunning {
		t.Errorf("record once the server started: %+v, want failed with cause running", rec)
	}
}

// inProcess is dalbang serve wired as serveCommand wires it, with the
// computer backend the test gives, run in the test's process on a loopback
// port of its own.
type inProcess struct {
	api

	srv    *server
	logs   *logBuffer
	cancel context.CancelFunc

	serving sync.WaitGroup
	// done closes once run has returned; runErr is final by then.
	done   chan struct{}
	runErr error

	stopOnce sync.Once
	stopErr  error
}

// startInProcess opens the server on dataDir and returns once it listens.
// The test's end stops it, unless the test stopped it first.
func startInProcess(t *testing.T, dataDir string, computers app.Computers) *inProcess {
	t.Helper()

	cfg := config{DataDir: dataDir, Listen: listen{Mode: httpin.ModeLoopback, Addr: "127.0.0.1:0"}}

	listeners, err := httpin.Listen(t.Context(), cfg.Listen.http())
	if err != nil {
		t.Fatal(err)
	}

	logs := &logBuffer{}

	srv, err := openServer(cfg, computers, slog.New(slog.NewJSONHandler(logs, nil)))
	if err != nil {
		_ = listeners.Close()
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	s := &inProcess{srv: srv, logs: logs, cancel: cancel, done: make(chan struct{})}

	s.serving.Go(func() {
		defer close(s.done)

		s.runErr = srv.run(ctx, listeners)
	})

	t.Cleanup(func() {
		if err := s.stop(t); err != nil {
			t.Errorf("stop: %v", err)
		}
	})

	s.base = "http://" + s.listening(t)

	return s
}

// listening waits for the server's listening log line and returns its
// address.
func (s *inProcess) listening(t *testing.T) string {
	t.Helper()

	deadline := time.NewTimer(time.Minute)
	defer deadline.Stop()

	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()

	for {
		if addr := s.logs.listeningAddr(t); addr != "" {
			return addr
		}

		select {
		case <-s.done:
			t.Fatalf("the server stopped before it listened: %v\n%s", s.runErr, s.logs)
		case <-deadline.C:
			t.Fatalf("the server did not listen within a minute:\n%s", s.logs)
		case <-poll.C:
		}
	}
}

// stop ends the server as SIGTERM does: run returns, then close gets the
// context that ended. It stops the server once, and returns the same error
// each time.
func (s *inProcess) stop(t *testing.T) error {
	s.stopOnce.Do(func() {
		s.cancel()
		s.serving.Wait()

		ended, end := context.WithCancel(t.Context())
		end()

		s.stopErr = errors.Join(s.runErr, s.srv.close(ended))
	})

	return s.stopErr
}

// claim claims the instance through the API and returns the admin's
// credentials and first session.
func (s *inProcess) claim(t *testing.T) (credentialsBody, sessionBody) {
	t.Helper()

	token, err := s.srv.app.IssueSetupToken(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	admin := credentialsBody{Email: "ada@example.com", Password: rand.Text()}
	claim := setupBody{Token: token, Email: admin.Email, Name: "Ada", Password: admin.Password}

	return admin, decodeAnswer[sessionBody](t, s.expect(t, post("/v1/setup", claim), nethttp.StatusCreated))
}

func (s *inProcess) me(t *testing.T, session sessionBody) accountBody {
	t.Helper()

	return decodeAnswer[accountBody](t, s.expect(t, get("/v1/me").as(session.AccessToken), nethttp.StatusOK))
}

// record returns owner's computer as the running server stores it.
func (s *inProcess) record(t *testing.T, owner port.AccountID) port.ComputerRecord {
	t.Helper()

	var rec port.ComputerRecord

	err := s.srv.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error

		rec, err = tx.Computer(ctx, owner)

		return err
	})
	if err != nil {
		t.Fatalf("read the computer of %s: %v", owner, err)
	}

	return rec
}

// stored opens the database a stopped server left in dataDir and returns
// owner's computer and the whole event log.
func stored(t *testing.T, dataDir string, owner port.AccountID) (port.ComputerRecord, []port.Event) {
	t.Helper()

	repo, err := dal.Open(filepath.Join(dataDir, "dalbang.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repo.Close() })

	if err := repo.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}

	var (
		rec    port.ComputerRecord
		events []port.Event
	)

	err = repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error
		if rec, err = tx.Computer(ctx, owner); err != nil {
			return err
		}

		events, err = tx.Events(ctx, 0, 1000)

		return err
	})
	if err != nil {
		t.Fatalf("read the stored computer of %s: %v", owner, err)
	}

	return rec, events
}

// stateChanges returns the computer.state_changed payloads of events, in
// log order.
func stateChanges(t *testing.T, events []port.Event) []port.ComputerStateChanged {
	t.Helper()

	var changes []port.ComputerStateChanged

	for _, e := range events {
		if e.Kind != port.KindComputerStateChanged {
			continue
		}

		var c port.ComputerStateChanged
		if err := json.Unmarshal(e.Payload, &c); err != nil {
			t.Fatalf("decode %s: %v", e.Payload, err)
		}

		changes = append(changes, c)
	}

	return changes
}

// testDesktop is a picture whose pixels differ by position, so a tile in
// the wrong place shows.
func testDesktop() *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, 96, 64))
	for y := range img.Rect.Dy() {
		for x := range img.Rect.Dx() {
			copy(img.Pix[img.PixOffset(x, y):], []byte{byte(x * 5), byte(y * 7), byte(x ^ y), 0xff})
		}
	}

	return img
}

// logBuffer keeps what a server logs, for every goroutine that logs.
type logBuffer struct {
	mu sync.Mutex
	// +checklocks:mu
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

// listeningAddr is the address of the API's listening log line, empty
// before the server logs it.
func (b *logBuffer) listeningAddr(t *testing.T) string {
	t.Helper()

	for _, record := range logRecords(t, b.String(), "listening") {
		if addr, ok := record["addr"].(string); ok && record["server"] == "api" {
			return addr
		}
	}

	return ""
}

// computerBody is a computer as the API shows it.
type computerBody struct {
	State  string `json:"state"`
	Detail string `json:"detail"`
}
