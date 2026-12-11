package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/semaphore"

	"gosuda.org/dalbang/internal/port"
)

var (
	errShuttingDown = fmt.Errorf("the server is shutting down: %w", port.ErrUnavailable)
	errNotReady     = fmt.Errorf("the computer is not ready: %w", port.ErrConflict)
)

// shutdownSaves bounds the saves a shutdown runs at once: each writes a
// computer's memory to disk, and a few at a time keep the disk busy without
// making every save wait on all the others.
const shutdownSaves = 4

// computers runs each account's one computer through the states of
// port.ComputerState (Invariant 4 of the design plan) and shows its screen.
// Each account's computer is a machine, made on first use and kept for the
// life of the process.
type computers struct {
	repo    port.Repo
	host    port.ComputerHost
	screens port.ScreenDialer
	opts    port.ComputerOptions
	keys    keyring
	// lives tells which sessions may still act; every LiveView use case
	// asks it, and each use ends with its session.
	lives *liveness

	// work tracks every goroutine that changes a computer or watches for
	// its end, so a shutdown can wait for the last of them.
	work sync.WaitGroup
	// stopping is closed when the shutdown begins, which ends the
	// retention pass's wait for its next run.
	stopping chan struct{}

	mu sync.Mutex
	// +checklocks:mu
	machines map[port.AccountID]*machine
	// +checklocks:mu
	closing bool
}

// newComputers returns the computers of c, whose Options are resolved.
func newComputers(repo port.Repo, c Computers, keys keyring) *computers {
	return &computers{
		repo: repo, host: c.Host, screens: c.Screens, opts: c.Options, keys: keys, lives: newLiveness(),
		stopping: make(chan struct{}), machines: map[port.AccountID]*machine{},
	}
}

func (c *computers) machine(owner port.AccountID) *machine {
	c.mu.Lock()
	defer c.mu.Unlock()

	m, ok := c.machines[owner]
	if !ok {
		m = &machine{c: c, owner: owner, turn: semaphore.NewWeighted(1)}
		c.machines[owner] = m
	}

	return m
}

// backend fails with port.ErrNoComputerBackend on a server without one.
func (c *computers) backend() error {
	if c.host == nil {
		return port.ErrNoComputerBackend
	}

	return nil
}

func (c *computers) isClosing() bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.closing
}

// admit counts a change in work unless the server is shutting down, so the
// count never rises from zero while Shutdown waits on it.
func (c *computers) admit() bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closing {
		return false
	}

	c.work.Add(1)

	return true
}

// machine is one account's computer as this process runs it. A change of
// its state holds turn from its first read of the record to its last write,
// so changes run one at a time. mu guards what the screen use cases share
// with the changes: the Ready computer, the screen lease and the idle timer.
type machine struct {
	c     *computers
	owner port.AccountID
	turn  *semaphore.Weighted
	// meetingJoins lets one join of a meeting run at a time, so two tasks
	// cannot both find the browser in no meeting and each open one.
	meetingJoins sync.Mutex

	mu sync.Mutex
	// +checklocks:mu
	run *running // set exactly while the computer is Ready
	// +checklocks:mu
	lease *lease
	// +checklocks:mu
	ended []endedLease // oldest first
	// +checklocks:mu
	unheld []*lease // ended, with what their holders held still to let go of
	// +checklocks:mu
	watchers int
	// guestUses counts the uses of useGuest under way, which keep the
	// computer from idling out.
	// +checklocks:mu
	guestUses int
	// +checklocks:mu
	idle *time.Timer // set while Ready
	// +checklocks:mu
	lastUse time.Time
	// freed is closed when the lease ends, for an agent that waits for the
	// screen; nil until one waits.
	// +checklocks:mu
	freed chan struct{}
	// humanChanges counts the leases of people that ended, so the agent can
	// tell that the screen changed under a person since it last looked.
	humanChanges atomic.Uint64

	// holds are the tabs a fill wrote a value too short to mask into, and
	// those its submit may have shown it in; the browser shows nothing of a
	// held tab.
	holds tabHolds
	// filledDocuments are the documents, as port.BrowserTab.Document names
	// them, that a fill wrote a value into, once for each such fill. A page
	// can draw a value outside the field the fill masked, so the agent gets
	// no screenshot while the tab in front shows one of them.
	// +checklocks:mu
	filledDocuments []string

	// unrecorded is a hibernation whose computer stopped but whose record
	// write failed: the next settle stores it, so the save is not lost.
	// Only the holder of turn uses it.
	unrecorded *transition
}

type step func(ctx context.Context, m *machine) (port.ComputerStatus, error)

// change runs fn on owner's computer as exclusive does, while the server
// has a host and is not shutting down. A change that waited for its turn
// while the shutdown began is refused then.
func (c *computers) change(ctx context.Context, owner port.AccountID, fn step) (port.ComputerStatus, error) {
	if err := c.backend(); err != nil {
		return port.ComputerStatus{}, err
	}

	m := c.machine(owner)
	if !c.admit() {
		return port.ComputerStatus{}, errShuttingDown
	}
	defer c.work.Done()

	return m.exclusive(ctx, func(ctx context.Context, m *machine) (port.ComputerStatus, error) {
		if c.isClosing() {
			return port.ComputerStatus{}, errShuttingDown
		}

		return fn(ctx, m)
	})
}

// exclusive runs fn once m's turn is free and holds the turn until fn
// returns. ctx bounds only the wait: fn runs to its end on a ctx detached
// from it, since a computer left halfway through a boot or a save would need
// the operator, and exclusive then fails with the cause of ctx.
func (m *machine) exclusive(ctx context.Context, fn step) (port.ComputerStatus, error) {
	if err := m.turn.Acquire(ctx, 1); err != nil {
		return port.ComputerStatus{}, context.Cause(ctx)
	}

	type outcome struct {
		status port.ComputerStatus
		err    error
	}

	done := make(chan outcome, 1)

	m.c.work.Go(func() {
		defer m.turn.Release(1)

		status, err := fn(context.WithoutCancel(ctx), m)
		done <- outcome{status, err}
	})

	select {
	case o := <-done:
		return o.status, o.err
	case <-ctx.Done():
		return port.ComputerStatus{}, context.Cause(ctx)
	}
}

func (c *computers) ComputerStatus(ctx context.Context, p port.Principal) (port.ComputerStatus, error) {
	if err := c.backend(); err != nil {
		return port.ComputerStatus{}, fmt.Errorf("computer status: %w", err)
	}

	rec, err := c.record(ctx, p.Account.ID)
	if err != nil {
		return port.ComputerStatus{}, fmt.Errorf("computer status: %w", err)
	}

	return rec.Status, nil
}

func (c *computers) WakeComputer(ctx context.Context, p port.Principal) (port.ComputerStatus, error) {
	status, err := c.change(ctx, p.Account.ID, func(ctx context.Context, m *machine) (port.ComputerStatus, error) {
		return m.wake(ctx, sessionStream(p.SessionID))
	})
	if err != nil {
		return port.ComputerStatus{}, fmt.Errorf("wake computer: %w", err)
	}

	return status, nil
}

func (c *computers) HibernateComputer(ctx context.Context, p port.Principal) (port.ComputerStatus, error) {
	status, err := c.change(ctx, p.Account.ID, func(ctx context.Context, m *machine) (port.ComputerStatus, error) {
		rec, err := m.settle(ctx)
		if err != nil {
			return port.ComputerStatus{}, err
		}

		return m.hibernate(ctx, rec, port.CauseRequested, sessionStream(p.SessionID))
	})
	if err != nil {
		return port.ComputerStatus{}, fmt.Errorf("hibernate computer: %w", err)
	}

	return status, nil
}

func (c *computers) ResetComputer(ctx context.Context, p port.Principal) (port.ComputerStatus, error) {
	status, err := c.change(ctx, p.Account.ID, func(ctx context.Context, m *machine) (port.ComputerStatus, error) {
		return m.reset(ctx, sessionStream(p.SessionID))
	})
	if err != nil {
		return port.ComputerStatus{}, fmt.Errorf("reset computer: %w", err)
	}

	return status, nil
}

func (c *computers) RecoverComputer(ctx context.Context, p port.Principal) (port.ComputerStatus, error) {
	status, err := c.change(ctx, p.Account.ID, func(ctx context.Context, m *machine) (port.ComputerStatus, error) {
		return m.recover(ctx, sessionStream(p.SessionID))
	})
	if err != nil {
		return port.ComputerStatus{}, fmt.Errorf("recover computer: %w", err)
	}

	return status, nil
}

// Shutdown hibernates every Ready computer, as a graceful stop of the
// server must, and refuses every change after it. Once every save is done
// it waits for the app's last background goroutine, so storage can close
// after it. ctx bounds the wait for changes under way; a save that has
// started runs to its end, and a Shutdown that fails returns without
// waiting.
func (c *computers) Shutdown(ctx context.Context) error {
	c.mu.Lock()
	if !c.closing {
		close(c.stopping)
	}
	c.closing = true
	machines := slices.Collect(maps.Values(c.machines))
	c.mu.Unlock()

	errs := make([]error, len(machines))

	var saves errgroup.Group
	saves.SetLimit(shutdownSaves)

	for i, m := range machines {
		saves.Go(func() error {
			_, errs[i] = m.exclusive(ctx, func(ctx context.Context, m *machine) (port.ComputerStatus, error) {
				rec, err := m.settle(ctx)
				if err != nil || rec.Status.State != port.StateReady {
					return rec.Status, err
				}

				return m.hibernate(ctx, rec, port.CauseShutdown, instanceStream)
			})

			return nil
		})
	}

	_ = saves.Wait()

	if err := errors.Join(errs...); err != nil {
		return err
	}

	c.work.Wait()

	return nil
}

// ReconcileComputers settles every stored computer. Run it once storage is
// migrated and before the server takes requests: no computer outlives the
// server that ran it, so a record left Ready or in the middle of a step
// becomes Failed, or Hibernated when it is Ready and names a checkpoint.
func (c *computers) ReconcileComputers(ctx context.Context) error {
	var records []port.ComputerRecord

	err := c.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		records, err = tx.Computers(ctx)

		return err
	})
	if err != nil {
		return fmt.Errorf("reconcile computers: %w", err)
	}

	var errs []error
	for _, rec := range records {
		_, err := c.machine(rec.Owner).exclusive(ctx, func(ctx context.Context, m *machine) (port.ComputerStatus, error) {
			settled, err := m.settle(ctx)

			return settled.Status, err
		})
		errs = append(errs, err)
	}

	return errors.Join(errs...)
}

// record returns owner's stored record, an Absent one before the first
// wake.
func (c *computers) record(ctx context.Context, owner port.AccountID) (port.ComputerRecord, error) {
	var rec port.ComputerRecord

	err := c.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		rec, err = tx.Computer(ctx, owner)

		return err
	})

	switch {
	case errors.Is(err, port.ErrNotFound):
		return port.ComputerRecord{Owner: owner, Status: port.ComputerStatus{State: port.StateAbsent}}, nil
	case err != nil:
		return port.ComputerRecord{}, err
	default:
		return rec, nil
	}
}

// transition is one change of a computer's status, which move stores.
type transition struct {
	to         port.ComputerStatus
	checkpoint port.CheckpointRef
	heldSites  []string
	heldTabs   []port.TabID
	cause      port.StateChangeCause
	actor      string
	also       []fact
	// guard, when set, decides in move's transaction whether the change
	// happens: its error stops it, and its facts are logged with it.
	guard func(ctx context.Context, tx port.RepoTx) ([]fact, error)
}

func to(state port.ComputerState) port.ComputerStatus {
	return port.ComputerStatus{State: state}
}

// move makes tr the computer's status, once CheckTransition allows it from
// rec, and logs computer.state_changed and tr.also in the same transaction.
// It returns the record as stored.
func (m *machine) move(ctx context.Context, rec port.ComputerRecord, tr transition) (port.ComputerRecord, error) {
	next := port.ComputerRecord{Owner: m.owner, Status: tr.to, Checkpoint: tr.checkpoint, HeldSites: tr.heldSites, HeldTabs: tr.heldTabs}
	next.Status.Since = time.Now()

	if err := port.CheckTransition(rec.Status.State, next.Status); err != nil {
		return rec, err
	}

	changed := fact{computerStream(m.owner), port.ComputerStateChanged{
		From:    rec.Status.State,
		To:      next.Status.State,
		Cause:   tr.cause,
		Detail:  next.Status.Detail,
		Failure: next.Status.Failure,
	}}

	err := m.c.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		facts := append([]fact{changed}, tr.also...)

		if tr.guard != nil {
			guarded, err := tr.guard(ctx, tx)
			if err != nil {
				return err
			}

			facts = append(facts, guarded...)
		}

		if err := tx.PutComputer(ctx, next); err != nil {
			return err
		}

		return appendEvents(ctx, tx, tr.actor, facts...)
	})
	if err != nil {
		return rec, fmt.Errorf("store the computer of %s as %s: %w", m.owner, next.Status.State, err)
	}

	return next, nil
}

// fail moves rec to Failed with cause and its fix, as the server found it.
// It keeps rec's checkpoint, which a recovery drops.
func (m *machine) fail(ctx context.Context, rec port.ComputerRecord, cause port.FailureCause, also ...fact) (port.ComputerRecord, error) {
	failure := &port.ComputerFailure{Cause: cause, Fix: fixFor(cause)}

	return m.move(ctx, rec, transition{
		to:         port.ComputerStatus{State: port.StateFailed, Failure: failure},
		checkpoint: rec.Checkpoint,
		heldSites:  rec.HeldSites,
		heldTabs:   rec.HeldTabs,
		cause:      port.CauseFailed,
		actor:      instanceStream,
		also:       also,
	})
}

// fixFor tells the operator what to do about a failure; the adapter's error,
// which can name host paths, goes to the server log beside it.
func fixFor(cause port.FailureCause) string {
	switch cause {
	case port.FailedProvisioning:
		return "Read the server log for why the computer's volumes or desktop image could not be made ready, fix that, then recover the computer."
	case port.FailedBooting:
		return "Read the server log for why the computer did not start, fix that, then recover the computer: it boots cold from its volumes."
	case port.FailedResetting:
		return "Read the server log for why the computer could not be stopped or its checkpoint deleted, fix that, then recover the computer."
	default:
		return "The computer stopped while it ran, by itself or with the server. Read the server log for why, then recover the computer: it boots cold from its volumes."
	}
}

// settle returns m's record once it is true. The caller holds the turn, so
// no step is under way: a record left in a step was cut short by a stopped
// server or a failed write and becomes Failed, and a Ready record whose
// computer no longer runs becomes Failed too, or Hibernated when it names a
// checkpoint.
func (m *machine) settle(ctx context.Context) (port.ComputerRecord, error) {
	rec, err := m.c.record(ctx, m.owner)
	if err != nil {
		return port.ComputerRecord{}, err
	}

	var cause port.FailureCause

	switch rec.Status.State {
	case port.StateProvisioning:
		cause = port.FailedProvisioning
	case port.StateBooting:
		cause = port.FailedBooting
	case port.StateResetting:
		cause = port.FailedResetting
	case port.StateReady:
		return m.settleReady(ctx, rec)
	default:
		return rec, nil
	}

	return m.fail(ctx, rec, cause)
}

func (m *machine) settleReady(ctx context.Context, rec port.ComputerRecord) (port.ComputerRecord, error) {
	m.mu.Lock()
	r := m.run
	m.mu.Unlock()

	if r != nil && !ended(r.comp) {
		return rec, nil
	}

	if tr := m.unrecorded; tr != nil {
		hibernated, err := m.move(ctx, rec, *tr)
		if err == nil {
			m.unrecorded = nil
		}

		return hibernated, err
	}

	comp, holder := m.leaveReady(ctx, leaveNow)
	if comp != nil {
		slog.ErrorContext(ctx, "the computer ended by itself", "owner", m.owner, "err", comp.Err())
		stopQuietly(ctx, m.owner, comp)
	}

	also := m.humanChanged(holder)
	if rec.Checkpoint != "" {
		return m.move(ctx, rec, transition{to: to(port.StateHibernated), checkpoint: rec.Checkpoint, heldSites: rec.HeldSites, heldTabs: rec.HeldTabs, cause: port.CauseShutdown, actor: instanceStream, also: also})
	}

	return m.fail(ctx, rec, port.FailedRunning, also...)
}

func ended(comp port.Computer) bool {
	select {
	case <-comp.Done():
		return true
	default:
		return false
	}
}

// enterReady makes comp m's Ready computer, started under policy, with its
// idle timer running and a watch on its end. The screen connection takes
// password and no other.
func (m *machine) enterReady(ctx context.Context, comp port.Computer, password string, policy port.TeamPolicy) {
	life, leave := context.WithCancel(ctx)
	screens := m.c.screens
	r := &running{
		comp:   comp,
		policy: policy,
		connect: func(ctx context.Context, onChange func(port.ScreenChange)) (port.Screen, error) {
			return screens.DialScreen(ctx, comp, password, onChange)
		},
		life:     life,
		leave:    leave,
		input:    semaphore.NewWeighted(1),
		watchers: map[*watcher]struct{}{},
	}

	m.mu.Lock()
	m.run = r
	m.idle = time.AfterFunc(m.c.opts.IdleTimeout, func() { m.idleOut(ctx, r) })
	m.touch()
	m.mu.Unlock()

	m.c.work.Go(func() { m.watchEnd(ctx, r) })
}

// leaving says whether leaveReady takes any Ready computer out of Ready, or
// only an idle one.
type leaving int

const (
	leaveNow leaving = iota
	// leaveIfIdle leaves only while nobody watches the screen or holds the
	// lease and nobody used the computer within the idle timeout. leaveReady
	// checks that under the same lock that takes the computer out of Ready,
	// so a use that arrives after the idle timer fired keeps it Ready.
	leaveIfIdle
)

// leaveReady takes m's computer out of Ready ahead of a step that ends it:
// the lease ends and lets go of what its holder held, the watchers and the
// screen connection end, and the idle timer stops. It returns the computer,
// nil when none was Ready or when, so told, it was in use, and the lease
// it ended.
func (m *machine) leaveReady(ctx context.Context, when leaving) (port.Computer, *lease) {
	m.mu.Lock()
	r := m.run
	if when == leaveIfIdle && !m.idleNow() {
		r = nil
	}
	if r == nil {
		m.mu.Unlock()

		return nil, nil
	}
	m.run = nil
	if m.idle != nil {
		m.idle.Stop()
		m.idle = nil
	}
	m.mu.Unlock()

	// Ending r's life first ends a screen dial under way, so neither a dial
	// that hangs nor a redial to let go of what the lease holds can keep
	// the computer Ready: letting go uses a live connection or none.
	r.leave()
	r.uses.Wait()

	// A writer that holds the input frees it once its write ends, within
	// the screen's write timeout; without a cancel, the wait cannot fail.
	_ = r.input.Acquire(context.WithoutCancel(ctx), 1)

	m.mu.Lock()
	// A lease whose deadline has passed ended by expiry, though its timer
	// may still wait for the input: the first end decides.
	m.expireDue(ctx)
	holder := m.endLease(endByLeavingReady)
	m.mu.Unlock()

	m.giveInput(ctx, r)
	r.closeScreen()

	return r.comp, holder
}

// watchEnd settles m when r's computer ends by itself while Ready. A step
// that ends the computer takes it out of Ready first, which ends r.life.
func (m *machine) watchEnd(ctx context.Context, r *running) {
	select {
	case <-r.comp.Done():
	case <-r.life.Done():
		return
	}

	if r.life.Err() != nil {
		return
	}

	_, err := m.c.change(ctx, m.owner, func(ctx context.Context, m *machine) (port.ComputerStatus, error) {
		rec, err := m.settle(ctx)

		return rec.Status, err
	})
	if err != nil && !errors.Is(err, errShuttingDown) {
		slog.ErrorContext(ctx, "the end of a computer could not be recorded", "owner", m.owner, "err", err)
	}
}

// used records a use of m's computer that changes nothing else.
func (m *machine) used() {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.touch()
}

// touch records a use of the computer now and restarts the idle timer.
//
// +checklocks:m.mu
func (m *machine) touch() {
	m.lastUse = time.Now()

	if m.idle != nil {
		m.idle.Reset(m.c.opts.IdleTimeout)
	}
}

// idleNow reports whether nobody watches the screen, holds the lease or
// moves a file, and nobody used the computer within the idle timeout.
//
// +checklocks:m.mu
func (m *machine) idleNow() bool {
	return m.watchers == 0 && m.lease == nil && m.guestUses == 0 && time.Since(m.lastUse) >= m.c.opts.IdleTimeout
}

// idleOut hibernates r's computer when it is still Ready and idle (see
// leaveIfIdle). A use, a watcher or holder that leaves included, restarts
// the timer, and so does an idle-out that fails, so a computer nobody
// touches again still idles out.
func (m *machine) idleOut(ctx context.Context, r *running) {
	_, err := m.c.change(ctx, m.owner, func(ctx context.Context, m *machine) (port.ComputerStatus, error) {
		rec, err := m.settle(ctx)
		if err != nil || rec.Status.State != port.StateReady {
			return rec.Status, err
		}

		return m.hibernate(ctx, rec, port.CauseIdle, instanceStream)
	})
	if err == nil || errors.Is(err, errShuttingDown) {
		return
	}

	slog.ErrorContext(ctx, "an idle computer could not hibernate", "owner", m.owner, "err", err)

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.run == r {
		m.idle.Reset(m.c.opts.IdleTimeout)
	}
}

func computerStream(owner port.AccountID) string { return "computer/" + string(owner) }

// screenPasswordBytes is all VNC Authentication uses: it keys DES with the
// first eight bytes of the password.
const screenPasswordBytes = 8

// newScreenPassword returns screenPasswordBytes characters of printable
// ASCII without the space, each drawn uniformly: a byte at or above the
// largest multiple of the alphabet's size is drawn again.
func newScreenPassword() string {
	const first, size = '!', '~' - '!' + 1

	b := make([]byte, 0, screenPasswordBytes)

	var draw [1]byte
	for len(b) < screenPasswordBytes {
		_, _ = rand.Read(draw[:])
		if draw[0] < 256/size*size {
			b = append(b, first+draw[0]%size)
		}
	}

	return string(b)
}
