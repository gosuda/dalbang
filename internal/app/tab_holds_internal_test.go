package app

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// holdsModel is the test's own bookkeeping of the tabs of a browser and the
// holds that stand on them, which tabHolds is checked against.
type holdsModel struct {
	h    tabHolds
	tabs []port.TabID
	open map[port.TabID]bool
	// fills are the releases of the fills whose hold of each tab stands, and
	// kept the tabs held that no fill gives back: those a checkpoint held,
	// a fill's listing showed, or a listing named while sites held every tab.
	fills map[port.TabID][]func()
	kept  map[port.TabID]bool
	// closed are the held tabs that a listing that began while they were held
	// did not show.
	closed map[port.TabID]bool
	// sites are the sites of the holds that name no tab, which hold every
	// tab until a listing succeeds.
	sites []string
}

func newHoldsModel(tabs ...port.TabID) *holdsModel {
	m := &holdsModel{tabs: tabs, open: map[port.TabID]bool{}, fills: map[port.TabID][]func(){}, kept: map[port.TabID]bool{}, closed: map[port.TabID]bool{}}
	for _, tab := range tabs {
		m.open[tab] = true
	}

	return m
}

// held is whether a read that names tab is refused: a tab stays held for such
// a read after it closes.
func (m *holdsModel) held(tab port.TabID) bool {
	return len(m.sites) > 0 || m.named(tab)
}

func (m *holdsModel) named(tab port.TabID) bool { return len(m.fills[tab]) > 0 || m.kept[tab] }

// heldTabs are the tabs a hold names that no listing showed closed.
func (m *holdsModel) heldTabs() []port.TabID {
	return slices.DeleteFunc(slices.Clone(m.tabs), func(tab port.TabID) bool { return !m.named(tab) || m.closed[tab] })
}

// hold is a fill into tab, which holds it before it writes.
func (m *holdsModel) hold(t *testing.T, tab port.TabID) {
	t.Helper()

	release, err := m.h.hold(tab)
	if err != nil {
		t.Fatalf("hold(%q): %v", tab, err)
	}

	m.fills[tab] = append(m.fills[tab], release)
	delete(m.closed, tab)
}

// giveBack is one of the fills into tab giving its hold back, having written
// nothing.
func (m *holdsModel) giveBack(rng *rand.Rand, tab port.TabID) {
	if n := len(m.fills[tab]); n > 0 {
		i := rng.IntN(n)
		m.fills[tab][i]()
		m.fills[tab] = slices.Delete(m.fills[tab], i, i+1)

		if !m.named(tab) {
			delete(m.closed, tab)
		}
	}
}

// holdReachable holds the tabs a fill's listing showed, which no fill gives
// back.
func (m *holdsModel) holdReachable(rng *rand.Rand) {
	var listed []port.TabID

	for _, tab := range m.tabs {
		if m.open[tab] && rng.IntN(2) == 0 {
			listed = append(listed, tab)
		}
	}

	m.h.holdReachable(listed)

	for _, tab := range listed {
		m.kept[tab] = true

		delete(m.closed, tab)
	}
}

// holdUnlisted is, now and then, a fill whose tabs the browser did not list.
func (m *holdsModel) holdUnlisted(rng *rand.Rand) {
	if rng.IntN(4) != 0 {
		return
	}

	m.sites = append(m.sites, "pay.example.com")
	m.h.holdUnlisted([]string{"pay.example.com"})
}

// checkpoint is a checkpoint and a restore from it. While sites hold every tab,
// the checkpoint keeps those sites and no tab.
func (m *holdsModel) checkpoint(t *testing.T) {
	t.Helper()

	saved, sites := m.h.checkpoint()
	if want := m.heldTabs(); len(m.sites) > 0 {
		if len(saved) != 0 || !slices.Equal(sites, m.sites) {
			t.Fatalf("checkpoint = %q, %q; want no tab and the sites %q", saved, sites, m.sites)
		}
	} else if !slices.Equal(saved, want) || len(sites) != 0 {
		t.Fatalf("checkpoint = %q, %q; want the held tabs %q and no site", saved, sites, want)
	}

	m.h.restore(saved, sites)

	m.fills, m.kept, m.closed = map[port.TabID][]func(){}, map[port.TabID]bool{}, map[port.TabID]bool{}
	for _, tab := range saved {
		m.kept[tab] = true
	}
}

// restoreUnnamed is, now and then, the restore of a checkpoint that names
// sites and no tab.
func (m *holdsModel) restoreUnnamed(rng *rand.Rand) {
	if rng.IntN(4) != 0 {
		return
	}

	m.sites = []string{"pay.example.com", "shop.example.com"}
	m.h.restore(nil, m.sites)

	m.fills, m.kept, m.closed = map[port.TabID][]func(){}, map[port.TabID]bool{}, map[port.TabID]bool{}
}

// listing is one listing of the open tabs, as the model arranges it: it
// fails, or shows the open tabs but one that a fill held while it ran, as a
// listing taken a moment before that tab opened does, or shows them while a
// fill gives back one of the holds that stood when it began.
type listing struct {
	fails     bool
	during    port.TabID
	givesBack bool
	atStart   []port.TabID
	shown     []port.TabID
}

func (m *holdsModel) arrange(rng *rand.Rand) *listing {
	l := &listing{atStart: m.heldTabs()}

	switch rng.IntN(4) {
	case 0:
		l.fails = true
	case 2:
		l.during = m.unheldOpenTab()
	case 3:
		l.givesBack = len(l.atStart) > 0
	}

	return l
}

// answer is what the browser answers to l.
func (m *holdsModel) answer(t *testing.T, rng *rand.Rand, l *listing) ([]port.TabID, error) {
	t.Helper()

	l.shown = slices.DeleteFunc(slices.Clone(m.tabs), func(tab port.TabID) bool { return !m.open[tab] || tab == l.during })

	if l.during != "" {
		m.hold(t, l.during)
	}

	if l.givesBack {
		m.giveBack(rng, l.atStart[rng.IntN(len(l.atStart))])
	}

	if l.fails {
		return l.shown, errors.New("the browser did not answer")
	}

	return l.shown, nil
}

// list is a listing of the open tabs. One that succeeds marks closed each
// tab held when it began that it does not show, which stays held for a read
// that names it unless the fill gave its hold back, and holds each tab it shows
// when sites held every tab, which it reports.
func (m *holdsModel) list(t *testing.T, rng *rand.Rand) {
	t.Helper()

	var (
		l     = m.arrange(rng)
		named = len(m.sites) == 0
	)

	settled := m.h.reconcile(func() ([]port.TabID, error) { return m.answer(t, rng, l) })

	if l.fails {
		if settled {
			t.Fatal("reconcile settled on a listing that failed")
		}

		return
	}

	if settled == named {
		t.Fatalf("reconcile settled = %v on a listing that succeeded while the sites held every tab = %v", settled, !named)
	}

	for _, tab := range l.atStart {
		if !m.open[tab] && m.named(tab) {
			m.closed[tab] = true
		}
	}

	if !named {
		for _, tab := range l.shown {
			m.kept[tab] = true

			delete(m.closed, tab)
		}

		m.sites = nil
	}
}

// unheldOpenTab returns an open tab nothing holds, or the zero TabID.
func (m *holdsModel) unheldOpenTab() port.TabID {
	for _, tab := range m.tabs {
		if m.open[tab] && !m.held(tab) {
			return tab
		}
	}

	return ""
}

// step does one random thing to the browser or the holds.
func (m *holdsModel) step(t *testing.T, rng *rand.Rand) {
	t.Helper()

	tab := m.tabs[rng.IntN(len(m.tabs))]

	ops := []func(){
		func() {
			if m.open[tab] {
				m.hold(t, tab)
			}
		},
		func() { m.giveBack(rng, tab) },
		func() { m.open[tab] = false },
		func() { m.list(t, rng) },
		func() { m.checkpoint(t) },
		func() { m.restoreUnnamed(rng) },
		func() { m.holdReachable(rng) },
		func() { m.holdUnlisted(rng) },
	}

	if i := rng.IntN(len(ops) + 1); i < len(ops) {
		ops[i]()
	}
}

// check compares tabHolds with the model: each tab alone, the set a
// checkpoint keeps, a read of an unknown tab, and a read of two tabs.
func (m *holdsModel) check(t *testing.T, step int, rng *rand.Rand) {
	t.Helper()

	for _, tab := range m.tabs {
		if got := m.h.refuses(tab); got != m.held(tab) {
			t.Fatalf("step %d: refuses(%q) = %v, want %v", step, tab, got, m.held(tab))
		}
	}

	m.checkCheckpoint(t, step)
	m.checkUnknownRead(t, step)

	a, b := m.tabs[rng.IntN(len(m.tabs))], m.tabs[rng.IntN(len(m.tabs))]
	if got, want := m.h.refuses(a, b), m.held(a) || m.held(b); got != want {
		t.Fatalf("step %d: refuses(%q, %q) = %v, want %v", step, a, b, got, want)
	}
}

// checkCheckpoint compares the held tabs a checkpoint would keep: none while
// sites hold every tab.
func (m *holdsModel) checkCheckpoint(t *testing.T, step int) {
	t.Helper()

	if len(m.sites) > 0 {
		return
	}

	if got, sites := m.h.checkpoint(); !slices.Equal(got, m.heldTabs()) || len(sites) != 0 {
		t.Fatalf("step %d: checkpoint() = %q, %q, want %q and no site", step, got, sites, m.heldTabs())
	}
}

// checkUnknownRead compares a read of an unknown tab, which is refused while
// any tab, or the sites that name none, hold every tab.
func (m *holdsModel) checkUnknownRead(t *testing.T, step int) {
	t.Helper()

	anyHeld := len(m.heldTabs()) > 0 || len(m.sites) > 0
	if m.h.refuses() != anyHeld || m.h.refuses("") != anyHeld || m.h.refuses(m.tabs[0], "") != anyHeld {
		t.Fatalf("step %d: a read of an unknown tab is refused = %v, want %v", step, !anyHeld, anyHeld)
	}
}

// TestTabHolds_randomRuns: a tab's hold ends in one way: the fill that took
// it gives it back, having written nothing. A tab that closes stays held for
// a read that names it, since that read may have been made while it was open,
// and a listing of the open tabs that began after the hold and no longer
// shows the tab ends its hold for a read of an unknown tab and for a
// checkpoint. Whatever else happens, a held tab is refused, and a tab nothing
// holds is not, and a read that covers several tabs, or an unknown one, is
// refused when any tab it covers is held. While holds name sites and no tab,
// every tab is held, and the first listing that succeeds holds each tab it
// shows. The oracle is the test's own bookkeeping of the holds that stand.
func TestTabHolds_randomRuns(t *testing.T) {
	for seed := range uint64(40) {
		t.Run(fmt.Sprintf("seed%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, 0xda1ba))
			m := newHoldsModel("a", "b", "c", "d")

			for step := range 300 {
				m.step(t, rng)
				m.check(t, step, rng)
			}
		})
	}
}

// TestTabHolds_zeroTabIsNoTab: the zero TabID names no tab, so no fill holds
// it and no checkpoint restores it, where a listing would never show it.
func TestTabHolds_zeroTabIsNoTab(t *testing.T) {
	var h tabHolds

	if _, err := h.hold(""); !errors.Is(err, errNoTab) {
		t.Errorf("hold of the zero TabID: error %v, want %v", err, errNoTab)
	}

	h.restore([]port.TabID{"", "a"}, nil)

	if got, _ := h.checkpoint(); !slices.Equal(got, []port.TabID{"a"}) {
		t.Errorf("tabs after a restore of the zero TabID and a = %q, want a alone", got)
	}
}

// stoppedFill is a browser whose fill the task's stop ends: FillForm stops the
// task, as a person does, and a listing fails once the context it gets has
// ended. It lists the tabs that were open before the fill and a tab that
// opened while the fill ran.
type stoppedFill struct {
	port.Browser

	stop   context.CancelFunc
	before []port.TabID
	opened port.TabID
}

func (b *stoppedFill) FillForm(ctx context.Context, _ port.FillRequest) error {
	b.stop()

	return ctx.Err()
}

func (b *stoppedFill) Tabs(ctx context.Context) ([]port.TabID, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return append(slices.Clone(b.before), b.opened), nil
}

// TestFillHeld_stopOfTheTaskDuringAFillStillHoldsEveryTabItListed: a fill that
// a stop of its task ended may have written, so every tab the browser lists
// after it is held, the tab it filled, the tab it opened and the tab that was
// open beside, found by a listing that the stop does not end. A tab the
// browser never listed is not held.
func TestFillHeld_stopOfTheTaskDuringAFillStillHoldsEveryTabItListed(t *testing.T) {
	var m machine

	ctx, stop := context.WithCancel(t.Context())
	b := &stoppedFill{stop: stop, before: []port.TabID{"filled", "beside"}, opened: "opened"}
	req := port.FillRequest{
		Origins:  []port.Origin{"https://pay.example.com"},
		Fields:   []port.FillField{{Field: port.FieldCardCode, Selector: "#cvc", Value: port.NewSecret([]byte("980"))}},
		Document: "document",
	}

	err := m.fillHeld(ctx, b, req, port.BrowserTab{ID: "filled", URL: "https://pay.example.com/checkout", Document: "document"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("fillHeld = %v, want the stop", err)
	}

	for tab, want := range map[port.TabID]bool{"filled": true, "opened": true, "beside": true, "later": false} {
		if got := m.holds.refuses(tab); got != want {
			t.Errorf("refuses(%q) = %v, want %v", tab, got, want)
		}
	}
}
