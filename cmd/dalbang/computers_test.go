package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	"image/draw"
	"image/png"
	"log/slog"
	nethttp "net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/coder/websocket"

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
	s := startInProcess(t, dir, app.Computers{Host: host, Screens: rfb.Dialer{}}, config{}.agent)
	_, admin := s.claim(t)
	owner := s.me(t, admin).ID

	s.change(t, admin, "wake", computerBody{State: "ready"})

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

	if changes := payloads[port.ComputerStateChanged](t, events, port.KindComputerStateChanged); len(changes) == 0 || changes[len(changes)-1].Cause != port.CauseShutdown {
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

	s := startInProcess(t, dir, app.Computers{}, config{}.agent)

	if rec := s.record(t, owner); rec.Status.State != port.StateFailed || rec.Status.Failure == nil || rec.Status.Failure.Cause != port.FailedRunning {
		t.Errorf("record once the server started: %+v, want failed with cause running", rec)
	}
}

// TestComputer_endToEnd runs one account's computer the way its clients
// do, through serve's wiring: dal storage, the app, the HTTP API, and the
// live screen on a loopback socket. The fake host's computers serve the fake
// RFB server, which the app reaches through rfb.Dialer. The account's laptop
// wakes the computer, watches it, takes the screen lease and holds a key
// down. Its phone takes the screen over, which must let go of the key and
// lock the laptop out. A hibernation and a second wake then restore the
// computer, and the event log holds every move and the human's hand-off.
func TestComputer_endToEnd(t *testing.T) {
	const controlL = 0xffe3

	desktop := testDesktop()
	host := computer.NewHost(desktop, nil)
	s := startInProcess(t, t.TempDir(), app.Computers{Host: host, Screens: rfb.Dialer{}}, config{}.agent)
	ada, laptop := s.claim(t)
	phone := decodeAnswer[sessionBody](t, s.expect(t, post("/v1/sessions", ada), nethttp.StatusCreated))
	owner := s.me(t, laptop).ID

	s.change(t, laptop, "wake", computerBody{State: "ready"})
	booted := running(t, host, owner)

	onLaptop := watch(t, s, laptop)
	onLaptop.paintUntil(t, desktop)
	onLaptop.acquire(t)
	onLaptop.send(t, keyMessage{Type: "key", Keysym: controlL, Down: true})
	waitKeys(t, booted, controlL, true)

	onPhone := watch(t, s, phone)
	onPhone.acquire(t)
	waitKeys(t, booted, controlL, true, false)
	onLaptop.send(t, keyMessage{Type: "key", Keysym: controlL, Down: true})
	onLaptop.wantError(t, "key", "forbidden")

	s.change(t, laptop, "hibernate", computerBody{State: "hibernated"})
	onPhone.wantError(t, "", "conflict")
	onPhone.wantClose(t, websocket.StatusNormalClosure)

	if _, ok := host.Running(owner); ok {
		t.Error("the computer runs after it hibernated")
	}

	s.change(t, phone, "wake", computerBody{State: "ready"})

	if from := running(t, host, owner).RestoredFrom(); from == "" {
		t.Error("the second wake booted cold, want a restore from the hibernation's checkpoint")
	}

	events := s.events(t)
	wantMoves(t, payloads[port.ComputerStateChanged](t, events, port.KindComputerStateChanged),
		"absent>provisioning", "provisioning>booting", "booting>ready", "ready>hibernated", "hibernated>booting", "booting>ready")
	wantHandOff(t, events)
}

// TestComputer_signOutEndsLiveScreen: a sign-out ends the screen socket the
// session opened before it, though the socket authenticated while the
// session was live. The socket gets an error frame with code
// unauthenticated and a 1008 close, the server lets go of the key its lease
// held and logs the lease's end, and the signed-out token opens no new
// socket. The account's other session keeps its screen and takes the lease.
func TestComputer_signOutEndsLiveScreen(t *testing.T) {
	const shiftL = 0xffe1

	desktop := testDesktop()
	host := computer.NewHost(desktop, nil)
	s := startInProcess(t, t.TempDir(), app.Computers{Host: host, Screens: rfb.Dialer{}}, config{}.agent)
	ada, laptop := s.claim(t)
	phone := decodeAnswer[sessionBody](t, s.expect(t, post("/v1/sessions", ada), nethttp.StatusCreated))
	owner := s.me(t, laptop).ID

	s.change(t, laptop, "wake", computerBody{State: "ready"})
	booted := running(t, host, owner)

	onPhone := watch(t, s, phone)
	onPhone.paintUntil(t, desktop)
	onLaptop := watch(t, s, laptop)
	onLaptop.paintUntil(t, desktop)
	onLaptop.acquire(t)
	onLaptop.send(t, keyMessage{Type: "key", Keysym: shiftL, Down: true})
	waitKeys(t, booted, shiftL, true)

	s.expect(t, request{method: nethttp.MethodDelete, path: "/v1/sessions/current"}.as(laptop.AccessToken), nethttp.StatusNoContent)

	onLaptop.wantError(t, "", "unauthenticated")
	onLaptop.wantClose(t, websocket.StatusPolicyViolation)
	waitKeys(t, booted, shiftL, true, false)

	again := watch(t, s, laptop)
	again.wantError(t, "auth", "unauthenticated")

	onPhone.acquire(t)

	released := payloads[port.ScreenLeaseReleased](t, s.events(t), port.KindScreenLeaseReleased)
	if len(released) != 1 || released[0].Reason != port.ReleasedOnSessionEnd {
		t.Errorf("screen.lease_released %+v, want one with reason %s", released, port.ReleasedOnSessionEnd)
	}

	if logged := s.logs.String(); strings.Contains(logged, "release the lease of a closed screen socket") {
		t.Errorf("the server logged a failed release for the signed-out socket:\n%s", logged)
	}
}

// wantMoves compares the moves of changes, each "from>to", with want.
func wantMoves(t *testing.T, changes []port.ComputerStateChanged, want ...string) {
	t.Helper()

	got := make([]string, len(changes))
	for i, c := range changes {
		got[i] = string(c.From) + ">" + string(c.To)
	}

	if !slices.Equal(got, want) {
		t.Errorf("computer.state_changed moves %q, want %q", got, want)
	}
}

// wantHandOff checks the screen events of the laptop's lease taken over by
// the phone's, which ended when the computer hibernated: two acquisitions,
// the laptop's lease released as taken over, and one human change, the
// phone's, which tells the agent to look at the screen again.
func wantHandOff(t *testing.T, events []port.Event) {
	t.Helper()

	acquired := payloads[port.ScreenLeaseAcquired](t, events, port.KindScreenLeaseAcquired)
	if len(acquired) != 2 || acquired[0].Holder == acquired[1].Holder {
		t.Fatalf("screen.lease_acquired %+v, want one by each of two sessions", acquired)
	}

	laptop, phone := acquired[0].Holder, acquired[1].Holder

	released := payloads[port.ScreenLeaseReleased](t, events, port.KindScreenLeaseReleased)
	if want := []port.ScreenLeaseReleased{{Holder: laptop, Reason: port.ReleasedByTakeover}}; !slices.Equal(released, want) {
		t.Errorf("screen.lease_released %+v, want %+v", released, want)
	}

	changed := payloads[port.ScreenHumanChanged](t, events, port.KindScreenHumanChanged)
	if want := []port.ScreenHumanChanged{{Holder: phone}}; !slices.Equal(changed, want) {
		t.Errorf("screen.human_changed %+v, want %+v", changed, want)
	}
}

// running returns owner's running computer on host.
func running(t *testing.T, host *computer.Host, owner port.AccountID) *computer.Computer {
	t.Helper()

	c, ok := host.Running(owner)
	if !ok {
		t.Fatalf("no computer of %s runs", owner)
	}

	return c
}

// waitKeys waits until the key events for keysym that c's screen received
// are want, true for a press, in order.
func waitKeys(t *testing.T, c *computer.Computer, keysym uint32, want ...bool) {
	t.Helper()

	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()

	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()

	for {
		got := keyPresses(c.Inputs(), keysym)
		if slices.Equal(got, want) {
			return
		}

		select {
		case <-deadline.C:
			t.Fatalf("key events for keysym %#x: %v, want %v", keysym, got, want)
		case <-poll.C:
		}
	}
}

// keyPresses picks the RFB KeyEvent messages for keysym out of inputs and
// returns their down flags.
func keyPresses(inputs [][]byte, keysym uint32) []bool {
	const keyEvent, keyEventBytes = 4, 8

	var downs []bool

	for _, msg := range inputs {
		if len(msg) == keyEventBytes && msg[0] == keyEvent && binary.BigEndian.Uint32(msg[4:]) == keysym {
			downs = append(downs, msg[1] != 0)
		}
	}

	return downs
}

// events returns the running server's whole event log.
func (s *inProcess) events(t *testing.T) []port.Event {
	t.Helper()

	var events []port.Event

	err := s.srv.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error

		events, err = tx.Events(ctx, 0, 1000)

		return err
	})
	if err != nil {
		t.Fatalf("read the event log: %v", err)
	}

	return events
}

// change runs the computer use case of POST /v1/computer/<use> and requires
// the computer it answers with to be want.
func (s *inProcess) change(t *testing.T, session sessionBody, use string, want computerBody) {
	t.Helper()

	if got := decodeAnswer[computerBody](t, s.expect(t, post("/v1/computer/"+use, nil).as(session.AccessToken), nethttp.StatusOK)); got != want {
		t.Fatalf("POST /v1/computer/%s: %+v, want %+v", use, got, want)
	}
}

// liveScreen is one client's socket on the live screen, and the screen as
// the tiles it received have painted it.
type liveScreen struct {
	conn   *websocket.Conn
	screen *image.RGBA
}

func watch(t *testing.T, s *inProcess, session sessionBody) *liveScreen {
	t.Helper()

	return &liveScreen{conn: dialScreen(t, s.base, session.AccessToken)}
}

// The wire shapes of the live screen's messages and text frames.
type (
	leaseMessage struct {
		Type string `json:"type"`
	}
	keyMessage struct {
		Type   string `json:"type"`
		Keysym uint32 `json:"keysym"`
		Down   bool   `json:"down"`
	}
	screenFrame struct {
		Type    string `json:"type"`
		Width   int    `json:"width"`
		Height  int    `json:"height"`
		Held    bool   `json:"held"`
		ReplyTo string `json:"reply_to"`
		Code    string `json:"code"`
	}
)

func (l *liveScreen) send(t *testing.T, msg any) {
	t.Helper()

	data, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}

	if err := l.conn.Write(t.Context(), websocket.MessageText, data); err != nil {
		t.Fatalf("send %s: %v", data, err)
	}
}

// read takes the next frame. It paints a tile or a resize onto the screen
// and returns nil, and returns every other frame.
func (l *liveScreen) read(t *testing.T) *screenFrame {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	typ, data, err := l.conn.Read(ctx)
	if err != nil {
		t.Fatalf("read the screen: %v", err)
	}

	if typ == websocket.MessageBinary {
		l.paint(t, data)

		return nil
	}

	var f screenFrame
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatalf("text frame %s: %v", data, err)
	}

	if f.Type != "resize" {
		return &f
	}

	l.screen = image.NewRGBA(image.Rect(0, 0, f.Width, f.Height))

	return nil
}

// paint draws one tile frame: a 9-byte header, codec, x, y, width and
// height, big-endian, then the image.
func (l *liveScreen) paint(t *testing.T, frame []byte) {
	t.Helper()

	const tileHeaderBytes, codecPNG = 9, 1

	if len(frame) < tileHeaderBytes || frame[0] != codecPNG || l.screen == nil {
		t.Fatalf("tile frame % x is not a PNG tile after a resize", frame[:min(len(frame), tileHeaderBytes)])
	}

	field := func(i int) int { return int(binary.BigEndian.Uint16(frame[1+2*i:])) }
	x, y := field(0), field(1)

	img, err := png.Decode(bytes.NewReader(frame[tileHeaderBytes:]))
	if err != nil {
		t.Fatalf("decode the tile at %d,%d: %v", x, y, err)
	}

	draw.Draw(l.screen, image.Rect(x, y, x+field(2), y+field(3)), img, img.Bounds().Min, draw.Src)
}

// next returns the next frame that is neither a tile nor a resize.
func (l *liveScreen) next(t *testing.T) screenFrame {
	t.Helper()

	for {
		if f := l.read(t); f != nil {
			return *f
		}
	}
}

// paintUntil reads tiles until the screen shows want.
func (l *liveScreen) paintUntil(t *testing.T, want *image.RGBA) {
	t.Helper()

	for l.screen == nil || l.screen.Rect != want.Rect || !bytes.Equal(l.screen.Pix, want.Pix) {
		if f := l.read(t); f != nil {
			t.Fatalf("frame %+v before the screen showed the desktop", *f)
		}
	}
}

// acquire takes the screen lease for this socket.
func (l *liveScreen) acquire(t *testing.T) {
	t.Helper()

	l.send(t, leaseMessage{Type: "acquire"})

	if f := l.next(t); f.Type != "lease" || !f.Held {
		t.Fatalf("answer to acquire: %+v, want a held lease", f)
	}
}

// wantError requires the next frame to be an error with code, answering the
// message type replyTo, or none when replyTo is empty.
func (l *liveScreen) wantError(t *testing.T, replyTo, code string) {
	t.Helper()

	if f := l.next(t); f.Type != "error" || f.ReplyTo != replyTo || f.Code != code {
		t.Errorf("frame %+v, want an error with code %s replying to %q", f, code, replyTo)
	}
}

// wantClose requires the server to close the socket with status.
func (l *liveScreen) wantClose(t *testing.T, status websocket.StatusCode) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	if _, _, err := l.conn.Read(ctx); websocket.CloseStatus(err) != status {
		t.Errorf("read after the error: %v, want close status %d", err, status)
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

// startInProcess opens the server on dataDir with computers and the agent
// that agent builds, and returns once it listens. The test's end stops it,
// unless the test stopped it first.
func startInProcess(t *testing.T, dataDir string, computers app.Computers, agent agentFor) *inProcess {
	t.Helper()

	cfg := config{DataDir: dataDir, Listen: listen{Mode: httpin.ModeLoopback, Addr: "127.0.0.1:0"}}
	cfg.Vault.identity = testVaultIdentity(t)

	listeners, err := httpin.Listen(t.Context(), cfg.Listen.http())
	if err != nil {
		t.Fatal(err)
	}

	logs := &logBuffer{}

	srv, err := openServer(cfg, computers, agent, slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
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

// payloads decodes the payloads of the events of kind, in log order.
func payloads[P any](t *testing.T, events []port.Event, kind port.EventKind) []P {
	t.Helper()

	var out []P

	for _, e := range events {
		if e.Kind != kind {
			continue
		}

		var p P
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatalf("decode %s: %v", e.Payload, err)
		}

		out = append(out, p)
	}

	return out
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

// vaultIdentity is the vault identity of every in-process server, so a
// server that restarts on a data directory opens what it sealed before.
var vaultIdentity = sync.OnceValues(age.GenerateHybridIdentity)

func testVaultIdentity(t *testing.T) *age.HybridIdentity {
	t.Helper()

	id, err := vaultIdentity()
	if err != nil {
		t.Fatalf("GenerateHybridIdentity: %v", err)
	}

	return id
}
