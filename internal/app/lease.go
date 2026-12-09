package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"maps"
	"slices"
	"time"
	"unicode"

	"gosuda.org/dalbang/internal/port"
)

// maxEndedLeases bounds how many ended leases a computer remembers, to tell
// an expired lease from a taken one and to let a holder release its own.
// shortcut: a lease older than the last maxEndedLeases ends is unknown, so
// it fails as one that is not p's.
const maxEndedLeases = 64

// lease is the one screen lease of a Ready computer: who holds it, until
// when, and what its holder holds down on the screen, so that whoever ends
// the lease can let go of it. keys, buttons and pointer change only while
// the computer's input is held (see takeInput).
type lease struct {
	id port.LeaseID
	// The holder is a person's session or, with session empty, a bot.
	session port.SessionID
	bot     port.BotID
	expires time.Time
	timer   *time.Timer
	keys    map[uint32]bool
	buttons uint8
	pointer image.Point
	// unbind stops the lease ending with its holder's session.
	unbind func() bool
}

// holder names the lease's holder as Event.Actor names who caused an event.
func (l *lease) holder() string {
	if l.bot != "" {
		return botStream(l.bot)
	}

	return sessionStream(l.session)
}

type endedLease struct {
	id      port.LeaseID
	session port.SessionID
	expired bool
}

// standing is where a lease named in a request stands for its session.
type standing int

const (
	leaseHeld     standing = iota // the current lease, the session's own
	leaseNotYours                 // another session's, or unknown
	leaseEnded                    // the session's, ended other than by expiry
	leaseExpired                  // the session's, ended first by expiry
)

func (s standing) err() error {
	switch s {
	case leaseHeld:
		return nil
	case leaseExpired:
		return fmt.Errorf("the screen lease expired; acquire the screen again: %w", port.ErrExpired)
	case leaseEnded:
		return fmt.Errorf("the screen lease has ended: %w", port.ErrForbidden)
	default:
		return fmt.Errorf("the screen lease is not yours: %w", port.ErrForbidden)
	}
}

type leaseEnd int

const (
	endByHolder leaseEnd = iota
	endOnExpiry
	endByTakeover
	endBySessionEnd
	endByLeavingReady
)

func (c *computers) AcquireScreen(ctx context.Context, p port.Principal) (port.ScreenLease, error) {
	if err := c.backend(); err != nil {
		return port.ScreenLease{}, fmt.Errorf("acquire the screen: %w", err)
	}

	m := c.machine(p.Account.ID)

	r, err := m.takeInput(ctx)
	if err != nil {
		return port.ScreenLease{}, fmt.Errorf("acquire the screen: %w", err)
	}
	defer m.giveInput(ctx, r)

	m.mu.Lock()
	defer m.mu.Unlock()

	// Checked under m.mu, so a session that ends after the check finds the
	// lease in place when its ending takes m.mu.
	if err := c.lives.check(p); err != nil {
		return port.ScreenLease{}, fmt.Errorf("acquire the screen: %w", err)
	}

	if r == nil || m.run != r {
		return port.ScreenLease{}, fmt.Errorf("acquire the screen: %w", errNotReady)
	}

	m.expireDue(ctx)

	next := &lease{
		id:      port.LeaseID(rand.Text()),
		session: p.SessionID,
		expires: time.Now().Add(c.opts.LeaseTimeout),
		keys:    map[uint32]bool{},
	}

	var facts []fact
	if old := m.lease; old != nil {
		facts = append(facts, m.released(old.holder(), port.ReleasedByTakeover))
	}
	facts = append(facts, fact{computerStream(m.owner), port.ScreenLeaseAcquired{Holder: next.holder()}})

	if err := m.log(ctx, next.holder(), facts...); err != nil {
		return port.ScreenLease{}, fmt.Errorf("acquire the screen: %w", err)
	}

	m.endLease(endByTakeover)
	timedOut := context.WithoutCancel(ctx)
	next.timer = time.AfterFunc(c.opts.LeaseTimeout, func() { m.leaseTimedOut(timedOut, next) })
	next.unbind = c.lives.onEnd(p, func() { m.sessionEnded(timedOut, next) })
	m.lease = next
	m.touch()

	return port.ScreenLease{ID: next.id, ExpiresAt: next.expires}, nil
}

func (c *computers) RenewScreen(ctx context.Context, p port.Principal, id port.LeaseID) (port.ScreenLease, error) {
	if err := c.backend(); err != nil {
		return port.ScreenLease{}, fmt.Errorf("renew the screen lease: %w", err)
	}

	m := c.machine(p.Account.ID)

	r, err := m.takeInput(ctx)
	if err != nil {
		return port.ScreenLease{}, fmt.Errorf("renew the screen lease: %w", err)
	}
	defer m.giveInput(ctx, r)

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := c.lives.check(p); err != nil {
		return port.ScreenLease{}, fmt.Errorf("renew the screen lease: %w", err)
	}

	if r == nil || m.run != r {
		return port.ScreenLease{}, fmt.Errorf("renew the screen lease: %w", errNotReady)
	}

	m.expireDue(ctx)

	l, s := m.held(p, id)
	if s != leaseHeld {
		return port.ScreenLease{}, fmt.Errorf("renew the screen lease: %w", s.err())
	}

	l.expires = time.Now().Add(c.opts.LeaseTimeout)
	l.timer.Reset(c.opts.LeaseTimeout)
	m.touch()

	return port.ScreenLease{ID: l.id, ExpiresAt: l.expires}, nil
}

func (c *computers) ReleaseScreen(ctx context.Context, p port.Principal, id port.LeaseID) error {
	if err := c.backend(); err != nil {
		return fmt.Errorf("release the screen: %w", err)
	}

	m := c.machine(p.Account.ID)

	r, err := m.takeInput(ctx)
	if err != nil {
		return fmt.Errorf("release the screen: %w", err)
	}
	defer m.giveInput(ctx, r)

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := c.lives.check(p); err != nil {
		return fmt.Errorf("release the screen: %w", err)
	}

	m.expireDue(ctx)

	l, s := m.held(p, id)

	switch s {
	case leaseHeld:
	case leaseEnded, leaseExpired:
		return nil
	default:
		return fmt.Errorf("release the screen: %w", s.err())
	}

	holder := l.holder()
	if err := m.log(ctx, holder, append([]fact{m.released(holder, port.ReleasedByHolder)}, m.humanChanged(l)...)...); err != nil {
		return fmt.Errorf("release the screen: %w", err)
	}

	m.endLease(endByHolder)

	return nil
}

// SendScreenInput sends while it holds the computer's input, which every
// ending of a lease holds too, so a key pressed under a lease is in its
// record before an ending lets go of what it holds, and the let-go comes
// before the next holder's input. It writes to the screen without m.mu.
func (c *computers) SendScreenInput(ctx context.Context, p port.Principal, id port.LeaseID, in port.ScreenInput) error {
	if err := in.Validate(); err != nil {
		return fmt.Errorf("send screen input: %w", err)
	}

	if err := c.backend(); err != nil {
		return fmt.Errorf("send screen input: %w", err)
	}

	m := c.machine(p.Account.ID)

	r, err := m.takeInput(ctx)
	if err != nil {
		return fmt.Errorf("send screen input: %w", err)
	}
	defer m.giveInput(ctx, r)

	l, err := m.inputLease(ctx, p, id, r)
	if err != nil {
		return fmt.Errorf("send screen input: %w", err)
	}

	screen, err := r.screenFor(ctx)
	if err != nil {
		return fmt.Errorf("send screen input: %w", err)
	}

	if err := l.send(screen, in); err != nil {
		return fmt.Errorf("send screen input: the screen connection failed: %w: %w", port.ErrUnavailable, err)
	}

	return nil
}

// inputLease returns p's lease named id when it is the current lease of r,
// the Ready computer whose input the caller holds, and records the use.
func (m *machine) inputLease(ctx context.Context, p port.Principal, id port.LeaseID, r *running) (*lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.c.lives.check(p); err != nil {
		return nil, err
	}

	if r == nil || m.run != r {
		return nil, errNotReady
	}

	m.expireDue(ctx)

	l, s := m.held(p, id)
	if s != leaseHeld {
		return nil, s.err()
	}

	m.touch()

	return l, nil
}

// takeInput waits for the input of m's Ready computer, which one goroutine
// at a time holds to write to its screen or to end its lease, and lets go
// of what the leases that ended without it held. It returns nil when no
// computer is Ready. Take the input before m.mu, never while holding it, so
// a screen that stops reading never holds up m.mu.
func (m *machine) takeInput(ctx context.Context) (*running, error) {
	m.mu.Lock()
	r := m.run
	m.mu.Unlock()

	if r == nil {
		return nil, nil
	}

	if err := r.input.Acquire(ctx, 1); err != nil {
		return nil, context.Cause(ctx)
	}

	m.letGoEnded(ctx, r)

	return r, nil
}

// giveInput lets go of what the leases that ended meanwhile held and frees
// r's input. It writes to the screen, so the caller has released m.mu.
func (m *machine) giveInput(ctx context.Context, r *running) {
	if r == nil {
		return
	}

	m.letGoEnded(ctx, r)
	r.input.Release(1)
}

// letGoEnded lets go of what each ended lease still holds, on r's screen.
// The caller holds r's input.
func (m *machine) letGoEnded(ctx context.Context, r *running) {
	m.mu.Lock()
	ended := m.unheld
	m.unheld = nil
	m.mu.Unlock()

	for _, l := range ended {
		m.letGo(context.WithoutCancel(ctx), r, l)
	}
}

// held returns where the lease named id stands for p's session, and the
// lease when it is p's current one.
//
// +checklocks:m.mu
func (m *machine) held(p port.Principal, id port.LeaseID) (*lease, standing) {
	if l := m.lease; l != nil && l.id == id {
		if l.session != p.SessionID {
			return nil, leaseNotYours
		}

		return l, leaseHeld
	}

	i := slices.IndexFunc(m.ended, func(e endedLease) bool { return e.id == id })

	switch {
	case i < 0 || m.ended[i].session != p.SessionID:
		return nil, leaseNotYours
	case m.ended[i].expired:
		return nil, leaseExpired
	default:
		return nil, leaseEnded
	}
}

// expireDue ends the lease when its heartbeat is overdue. Every use of the
// lease calls it first, since the expiry timer may not have run yet.
//
// +checklocks:m.mu
func (m *machine) expireDue(ctx context.Context) {
	l := m.lease
	if l == nil || time.Now().Before(l.expires) {
		return
	}

	holder := l.holder()
	if err := m.log(context.WithoutCancel(ctx), holder, append([]fact{m.released(holder, port.ReleasedOnExpiry)}, m.humanChanged(l)...)...); err != nil {
		slog.ErrorContext(ctx, "the expiry of a screen lease could not be logged", "owner", m.owner, "err", err)
	}

	m.endLease(endOnExpiry)
}

func (m *machine) leaseTimedOut(ctx context.Context, l *lease) {
	r, _ := m.takeInput(ctx) // ctx never ends
	defer m.giveInput(ctx, r)

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.lease == l {
		m.expireDue(ctx)
	}
}

// sessionEnded ends l when its holder's session ends, as a release would,
// unless l ended first.
func (m *machine) sessionEnded(ctx context.Context, l *lease) {
	r, _ := m.takeInput(ctx) // ctx never ends
	defer m.giveInput(ctx, r)

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.lease != l {
		return
	}

	holder := l.holder()
	if err := m.log(ctx, holder, append([]fact{m.released(holder, port.ReleasedOnSessionEnd)}, m.humanChanged(l)...)...); err != nil {
		slog.ErrorContext(ctx, "the end of a screen lease with its session could not be logged", "owner", m.owner, "err", err)
	}

	m.endLease(endBySessionEnd)
}

// endLease ends the lease, if any: it remembers how the lease ended,
// leaves what its holder holds for the holder of the input to let go of,
// and wakes whoever waits for the screen. It returns the lease, nil when
// there was none.
//
// +checklocks:m.mu
func (m *machine) endLease(how leaseEnd) *lease {
	l := m.lease
	if l == nil {
		return nil
	}

	if m.freed != nil {
		close(m.freed)
		m.freed = nil
	}

	l.timer.Stop()
	l.unbind()
	m.unheld = append(m.unheld, l)

	m.ended = append(m.ended, endedLease{id: l.id, session: l.session, expired: how == endOnExpiry})
	if len(m.ended) > maxEndedLeases {
		m.ended = slices.Delete(m.ended, 0, 1)
	}

	m.lease = nil
	m.touch()

	return l
}

// letGo releases every key and button l's holder still holds, so neither
// the next holder nor a restored computer inherits them. The caller holds
// r's input.
func (m *machine) letGo(ctx context.Context, r *running, l *lease) {
	if len(l.keys) == 0 && l.buttons == 0 {
		return
	}

	screen, err := r.screenFor(ctx)
	if err == nil {
		err = l.release(screen)
	}

	if err != nil {
		slog.ErrorContext(ctx, "keys or buttons of an ended screen lease may stay held", "owner", m.owner, "err", err)
	}

	clear(l.keys)
	l.buttons = 0
}

func (m *machine) log(ctx context.Context, actor string, facts ...fact) error {
	return m.c.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return appendEvents(ctx, tx, actor, facts...)
	})
}

func (m *machine) released(holder string, why port.LeaseReleaseReason) fact {
	return fact{computerStream(m.owner), port.ScreenLeaseReleased{Holder: holder, Reason: why}}
}

// humanChanged tells the agent that a person controlled the screen until
// now, when l, the lease that ended, was a person's, so it looks again
// before it acts.
func (m *machine) humanChanged(l *lease) []fact {
	if l == nil || l.bot != "" {
		return nil
	}

	m.humanChanges.Add(1)

	return []fact{{computerStream(m.owner), port.ScreenHumanChanged{Holder: l.holder()}}}
}

// send sends in to screen and keeps l's record of what stays held.
func (l *lease) send(screen port.RemoteInput, in port.ScreenInput) error {
	switch in := in.(type) {
	case port.KeyInput:
		return l.key(screen, in.Keysym, in.Down)
	case port.PointerInput:
		if err := screen.Pointer(in.Buttons, in.X, in.Y); err != nil {
			return err
		}

		l.buttons, l.pointer = in.Buttons, image.Pt(in.X, in.Y)

		return nil
	case port.TextInput:
		for _, r := range in.Text {
			if err := errors.Join(l.key(screen, textKeysym(r), true), l.key(screen, textKeysym(r), false)); err != nil {
				return err
			}
		}

		return nil
	default:
		return fmt.Errorf("screen input %T is not known", in)
	}
}

// release sends a key-up for each key l's holder holds and, when it holds
// a button, a pointer event with none.
func (l *lease) release(screen port.RemoteInput) error {
	var errs []error
	for _, keysym := range slices.Sorted(maps.Keys(l.keys)) {
		errs = append(errs, screen.Key(keysym, false))
	}

	if l.buttons != 0 {
		errs = append(errs, screen.Pointer(0, l.pointer.X, l.pointer.Y))
	}

	return errors.Join(errs...)
}

func (l *lease) key(screen port.RemoteInput, keysym uint32, down bool) error {
	if err := screen.Key(keysym, down); err != nil {
		return err
	}

	if down {
		l.keys[keysym] = true
	} else {
		delete(l.keys, keysym)
	}

	return nil
}

// The X11 keysyms text needs beyond the characters (keysymdef.h).
const (
	keysymReturn  uint32 = 0xff0d
	keysymTab     uint32 = 0xff09
	keysymUnicode uint32 = 0x01000000
)

// textKeysym is the keysym that types r: Latin-1 characters are their own
// keysyms, newline and tab are the Return and Tab keys, and every other
// character is its Unicode keysym. That rests on Xvnc binding a keysym its
// keymap lacks to a free keycode, which no test against the desktop image
// has checked yet. TextInput.Validate lets no other control character
// through.
func textKeysym(r rune) uint32 {
	switch {
	case r == '\n':
		return keysymReturn
	case r == '\t':
		return keysymTab
	case r >= 0 && r <= 0xff:
		return uint32(r)
	case r > 0xff && r <= unicode.MaxRune:
		return keysymUnicode | uint32(r)
	default:
		return keysymUnicode | unicode.ReplacementChar
	}
}

// screenHeld refuses the agent the screen while a person or another bot
// holds its lease; freed is closed when that lease ends.
type screenHeld struct {
	holder string
	freed  <-chan struct{}
}

func (e *screenHeld) Error() string { return "the screen is held by " + e.holder }

// agentInput sends inputs to the screen of m's Ready computer under bot's
// lease, which it takes when nobody holds the lease and renews when bot
// holds it already. The agent never takes the screen from another holder:
// it fails with a *screenHeld to wait on.
//
// The agent acts only on the screen it saw, v: it fails with errNotReady when
// v's computer is no longer the Ready one, and with errPersonUsed when a
// person's lease has ended since v was taken. It compares under m.mu while
// holding the computer's input, as every ending of a lease does, so no
// person's lease can end between the comparison and the input.
func (m *machine) agentInput(ctx context.Context, bot port.BotID, v view, inputs ...port.ScreenInput) error {
	r, err := m.takeInput(ctx)
	if err != nil {
		return err
	}
	defer m.giveInput(ctx, r)

	if r == nil || r != v.run {
		return errNotReady
	}

	l, err := m.agentLease(ctx, r, bot, v.seen)
	if err != nil {
		return err
	}

	screen, err := r.screenFor(ctx)
	if err != nil {
		return err
	}

	for _, in := range inputs {
		if err := l.send(screen, in); err != nil {
			return fmt.Errorf("the screen connection failed: %w: %w", port.ErrUnavailable, err)
		}
	}

	return nil
}

// agentLease returns bot's lease of r's screen, renewed or new, when no
// person's lease ended after the seen-th. The caller holds r's input.
func (m *machine) agentLease(ctx context.Context, r *running, bot port.BotID, seen uint64) (*lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.run != r {
		return nil, errNotReady
	}

	m.expireDue(ctx)

	if l := m.lease; l != nil && l.bot != bot {
		if m.freed == nil {
			m.freed = make(chan struct{})
		}

		return nil, &screenHeld{holder: l.holder(), freed: m.freed}
	}

	if m.humanChanges.Load() != seen {
		return nil, errPersonUsed
	}

	if l := m.lease; l != nil {
		l.expires = time.Now().Add(m.c.opts.LeaseTimeout)
		l.timer.Reset(m.c.opts.LeaseTimeout)
		m.touch()

		return l, nil
	}

	next := &lease{
		id:      port.LeaseID(rand.Text()),
		bot:     bot,
		expires: time.Now().Add(m.c.opts.LeaseTimeout),
		keys:    map[uint32]bool{},
		unbind:  func() bool { return true },
	}

	if err := m.log(ctx, next.holder(), fact{computerStream(m.owner), port.ScreenLeaseAcquired{Holder: next.holder()}}); err != nil {
		return nil, err
	}

	timedOut := context.WithoutCancel(ctx)
	next.timer = time.AfterFunc(m.c.opts.LeaseTimeout, func() { m.leaseTimedOut(timedOut, next) })
	m.lease = next
	m.touch()

	return next, nil
}

// releaseAgent ends bot's lease, if it holds one, once its task is done
// with the screen.
func (m *machine) releaseAgent(ctx context.Context, bot port.BotID) {
	r, _ := m.takeInput(ctx)
	defer m.giveInput(ctx, r)

	m.mu.Lock()
	defer m.mu.Unlock()

	l := m.lease
	if l == nil || l.bot != bot {
		return
	}

	if err := m.log(ctx, l.holder(), m.released(l.holder(), port.ReleasedByHolder)); err != nil {
		slog.ErrorContext(ctx, "the release of the agent's screen lease could not be logged", "owner", m.owner, "err", err)
	}

	m.endLease(endByHolder)
}
