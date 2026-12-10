package app_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"image"
	"io"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/computer"
	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/out/rfb"
	"gosuda.org/dalbang/internal/port"
)

const (
	idleTimeout  = 10 * time.Minute
	leaseTimeout = 15 * time.Second
)

// rig is an App on memrepo and the fake computer host. Make it inside a
// synctest bubble: the timers, pipes and locks of all three must belong to
// it.
type rig struct {
	t    *testing.T
	app  *app.App
	repo *memrepo.Repo
	// store is repo as the app sees it, which a test can make stall or fail.
	store *flakyRepo
	host  *computer.Host
	// screens can freeze every guest screen connection.
	screens *freezingScreens
	// watchers runs the test's WatchScreen calls, which the shutdown at the
	// end of the test ends.
	watchers sync.WaitGroup
}

// newRig returns a rig whose app shuts down when the test ends, so that no
// computer, timer or connection outlives the bubble.
func newRig(t *testing.T) *rig {
	t.Helper()

	return newRigWith(t, nil, app.Agent{})
}

// newRigWith returns a rig as newRig does, whose computers answer Exec with
// exec and whose bots run with ag.
func newRigWith(t *testing.T, exec computer.Exec, ag app.Agent) *rig {
	t.Helper()

	r := &rig{t: t, repo: memrepo.New(), host: computer.NewHost(picture(64, 48, 1), exec), screens: &freezingScreens{frozen: make(chan struct{})}}
	r.store = &flakyRepo{Repo: r.repo}
	r.app = appWith(t, r.store, app.Computers{
		Host:    r.host,
		Screens: r.screens,
		Options: port.ComputerOptions{IdleTimeout: idleTimeout, LeaseTimeout: leaseTimeout},
	}, ag)
	t.Cleanup(func() {
		if err := r.app.Shutdown(context.Background()); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
		r.watchers.Wait()
	})

	return r
}

// person stores an account named id, whose address someone else named, and
// returns a principal for its session "ses-<id>".
func (r *rig) person(id string) port.Principal {
	r.t.Helper()

	acc := port.Account{ID: port.AccountID(id), Email: id + "@example.com", Name: id, Role: port.RoleMember, CreatedAt: time.Now(), EmailConfirmed: true}
	err := r.repo.Tx(r.t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateAccount(ctx, acc, "$argon2id$v=19$m=19456,t=2,p=1$c29tZXNhbHQ$c29tZWhhc2g")
	})
	if err != nil {
		r.t.Fatalf("CreateAccount %s: %v", id, err)
	}

	p, _ := r.session(acc.ID, port.SessionID("ses-"+id))

	return p
}

// otherSession starts session id for p's account and returns its principal.
func (r *rig) otherSession(p port.Principal, id string) port.Principal {
	r.t.Helper()

	other, _ := r.session(p.Account.ID, port.SessionID(id))

	return other
}

// session stores session id of account with fresh tokens, as a sign-in
// would without argon2id's cost, and authenticates it: a principal comes
// only from Authenticate, which lets its session act.
func (r *rig) session(account port.AccountID, id port.SessionID) (port.Principal, port.Session) {
	r.t.Helper()

	now := time.Now()
	sess := port.Session{
		AccessToken:      rand.Text(),
		AccessExpiresAt:  now.Add(time.Hour),
		RefreshToken:     rand.Text(),
		RefreshExpiresAt: now.Add(30 * 24 * time.Hour),
	}
	rec := port.SessionRecord{ID: id, AccountID: account, Current: port.SessionHashes{
		AccessHash:       sha256.Sum256([]byte(sess.AccessToken)),
		AccessExpiresAt:  sess.AccessExpiresAt,
		RefreshHash:      sha256.Sum256([]byte(sess.RefreshToken)),
		RefreshExpiresAt: sess.RefreshExpiresAt,
	}}

	err := r.repo.Tx(r.t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateSession(ctx, rec)
	})
	if err != nil {
		r.t.Fatalf("CreateSession %s: %v", id, err)
	}

	p, err := r.app.Authenticate(r.t.Context(), sess.AccessToken)
	if err != nil {
		r.t.Fatalf("Authenticate %s: %v", id, err)
	}

	return p, sess
}

func (r *rig) wake(p port.Principal) port.ComputerStatus {
	r.t.Helper()

	s, err := r.app.WakeComputer(r.t.Context(), p)
	if err != nil {
		r.t.Fatalf("WakeComputer: %v", err)
	}

	return s
}

func (r *rig) hibernate(p port.Principal) port.ComputerStatus {
	r.t.Helper()

	s, err := r.app.HibernateComputer(r.t.Context(), p)
	if err != nil {
		r.t.Fatalf("HibernateComputer: %v", err)
	}

	return s
}

func (r *rig) running(p port.Principal) *computer.Computer {
	r.t.Helper()

	c, ok := r.host.Running(p.Account.ID)
	if !ok {
		r.t.Fatalf("no computer runs for %s", p.Account.ID)
	}

	return c
}

func (r *rig) record(owner port.AccountID) port.ComputerRecord {
	r.t.Helper()

	var rec port.ComputerRecord

	err := r.repo.Tx(r.t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error

		rec, err = tx.Computer(ctx, owner)

		return err
	})
	if err != nil {
		r.t.Fatalf("Computer %s: %v", owner, err)
	}

	return rec
}

// changes returns the computer.state_changed payloads of owner's computer,
// in log order.
func (r *rig) changes(owner port.AccountID) []port.ComputerStateChanged {
	r.t.Helper()

	var out []port.ComputerStateChanged

	for _, e := range storedEvents(r.t, r.repo) {
		if e.Kind != port.KindComputerStateChanged || e.Stream != "computer/"+string(owner) {
			continue
		}

		var c port.ComputerStateChanged
		if err := json.Unmarshal(e.Payload, &c); err != nil {
			r.t.Fatalf("decode %s: %v", e.Payload, err)
		}

		out = append(out, c)
	}

	return out
}

// moves returns the from and to of each change, as "from>to".
func moves(changes []port.ComputerStateChanged) []string {
	out := make([]string, len(changes))
	for i, c := range changes {
		out[i] = string(c.From) + ">" + string(c.To)
	}

	return out
}

func wantMoves(t *testing.T, changes []port.ComputerStateChanged, want ...string) {
	t.Helper()

	if got := moves(changes); !slices.Equal(got, want) {
		t.Errorf("state changes %v, want %v", got, want)
	}
}

// wantState compares the state and detail of got with want's.
func wantState(t *testing.T, what string, got, want port.ComputerStatus) {
	t.Helper()

	if got.State != want.State || got.Detail != want.Detail {
		t.Errorf("%s: status %+v, want %s with detail %q", what, got, want.State, want.Detail)
	}
}

func to(state port.ComputerState) port.ComputerStatus { return port.ComputerStatus{State: state} }

func wantFailure(t *testing.T, what string, s port.ComputerStatus, cause port.FailureCause) {
	t.Helper()

	if s.State != port.StateFailed || s.Failure == nil || s.Failure.Cause != cause || s.Failure.Fix == "" {
		t.Errorf("%s: status %+v, want failed with cause %s and a fix", what, s, cause)
	}
}

// flakyRepo is a memrepo that a test can make wait before its next
// transaction, or fail its next read or write of a computer record, as a busy
// or failing database would.
type flakyRepo struct {
	*memrepo.Repo

	mu sync.Mutex
	// +checklocks:mu
	stall time.Duration
	// +checklocks:mu
	failRead error
	// +checklocks:mu
	failWrite error
	// +checklocks:mu
	failTranscript error
	// cursorFailures is how many of the next trigger cursor writes fail
	// with failCursor.
	// +checklocks:mu
	cursorFailures int
	// +checklocks:mu
	failCursor error
	// unmarkedStall stalls the next transaction whose context lacks
	// stallMark, before it begins.
	// +checklocks:mu
	unmarkedStall time.Duration
	// txs counts the transactions the app began.
	txs atomic.Int64
}

// stallMark marks the context of a caller whose transactions
// stallNextUnmarked lets through.
type stallMark struct{}

// stallNextUnmarked stalls, by d, the next transaction begun on a context
// without stallMark, such as a runner's, which a test's call does not
// start.
func (f *flakyRepo) stallNextUnmarked(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.unmarkedStall = d
}

func (f *flakyRepo) stallNext(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.stall = d
}

func (f *flakyRepo) failNextRead(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.failRead = err
}

func (f *flakyRepo) failNextTranscript(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.failTranscript = err
}

func (f *flakyRepo) takeTranscriptFailure() error {
	f.mu.Lock()
	defer f.mu.Unlock()

	err := f.failTranscript
	f.failTranscript = nil

	return err
}

func (f *flakyRepo) failNextWrite(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.failWrite = err
}

func (f *flakyRepo) failCursorWrites(n int, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.cursorFailures, f.failCursor = n, err
}

func (f *flakyRepo) takeCursorFailure() error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.cursorFailures == 0 {
		return nil
	}

	f.cursorFailures--

	return f.failCursor
}

func (f *flakyRepo) Tx(ctx context.Context, fn func(context.Context, port.RepoTx) error) error {
	f.txs.Add(1)

	f.mu.Lock()
	d := f.stall
	f.stall = 0

	if ctx.Value(stallMark{}) == nil && f.unmarkedStall > 0 {
		d, f.unmarkedStall = f.unmarkedStall, 0
	}
	f.mu.Unlock()

	time.Sleep(d)

	return f.Repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return fn(ctx, flakyTx{RepoTx: tx, f: f})
	})
}

func (f *flakyRepo) takeReadFailure() error {
	f.mu.Lock()
	defer f.mu.Unlock()

	err := f.failRead
	f.failRead = nil

	return err
}

func (f *flakyRepo) takeWriteFailure() error {
	f.mu.Lock()
	defer f.mu.Unlock()

	err := f.failWrite
	f.failWrite = nil

	return err
}

type flakyTx struct {
	port.RepoTx
	f *flakyRepo
}

func (t flakyTx) Computer(ctx context.Context, owner port.AccountID) (port.ComputerRecord, error) {
	if err := t.f.takeReadFailure(); err != nil {
		return port.ComputerRecord{}, err
	}

	return t.RepoTx.Computer(ctx, owner)
}

func (t flakyTx) Transcript(ctx context.Context, bot port.BotID) ([]port.Message, error) {
	if err := t.f.takeTranscriptFailure(); err != nil {
		return nil, err
	}

	return t.RepoTx.Transcript(ctx, bot)
}

func (t flakyTx) SetTriggerCursor(ctx context.Context, routine port.RoutineID, id port.TriggerID, c port.TriggerCursor) error {
	if err := t.f.takeCursorFailure(); err != nil {
		return err
	}

	return t.RepoTx.SetTriggerCursor(ctx, routine, id, c)
}

func (t flakyTx) PutComputer(ctx context.Context, rec port.ComputerRecord) error {
	if err := t.f.takeWriteFailure(); err != nil {
		return err
	}

	return t.RepoTx.PutComputer(ctx, rec)
}

// freezingScreens dials screens with rfb.Dialer through guest connections
// that freeze on demand: once frozen, a connection neither reads nor writes
// until it is closed, as one to a hung Xvnc that keeps it open.
type freezingScreens struct {
	frozen chan struct{}
	once   sync.Once
}

// freeze freezes every screen connection, open now or dialled later.
func (s *freezingScreens) freeze() { s.once.Do(func() { close(s.frozen) }) }

func (s *freezingScreens) DialScreen(ctx context.Context, guest port.GuestDialer, password string, onChange func(port.ScreenChange)) (port.Screen, error) {
	return rfb.Dialer{}.DialScreen(ctx, freezingGuest{GuestDialer: guest, frozen: s.frozen}, password, onChange)
}

type freezingGuest struct {
	port.GuestDialer
	frozen <-chan struct{}
}

func (g freezingGuest) DialGuest(ctx context.Context, guestPort uint16) (io.ReadWriteCloser, error) {
	rwc, err := g.GuestDialer.DialGuest(ctx, guestPort)
	if err != nil {
		return nil, err
	}

	return &freezingConn{rwc: rwc, frozen: g.frozen, closed: make(chan struct{})}, nil
}

type freezingConn struct {
	rwc    io.ReadWriteCloser
	frozen <-chan struct{}
	closed chan struct{}
	once   sync.Once
}

func (c *freezingConn) Read(p []byte) (int, error) {
	if err := c.stall(); err != nil {
		return 0, err
	}

	return c.rwc.Read(p)
}

func (c *freezingConn) Write(p []byte) (int, error) {
	if err := c.stall(); err != nil {
		return 0, err
	}

	return c.rwc.Write(p)
}

// stall waits for the close of a frozen connection.
func (c *freezingConn) stall() error {
	select {
	case <-c.frozen:
		<-c.closed

		return net.ErrClosed
	default:
		return nil
	}
}

func (c *freezingConn) Close() error {
	c.once.Do(func() { close(c.closed) })

	return c.rwc.Close()
}

// picture is a w by h image whose pixels differ by position and seed, so
// a misplaced or stale tile shows.
func picture(w, h int, seed byte) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			copy(img.Pix[img.PixOffset(x, y):], []byte{byte(x*7) + seed, byte(y*13) ^ seed, byte(x+y) * seed, 0xff})
		}
	}

	return img
}
