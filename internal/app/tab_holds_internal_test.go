package app

import (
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
	// restored the tabs a checkpoint holds, which no fill gives back.
	fills    map[port.TabID][]func()
	restored map[port.TabID]bool
}

func newHoldsModel(tabs ...port.TabID) *holdsModel {
	m := &holdsModel{tabs: tabs, open: map[port.TabID]bool{}, fills: map[port.TabID][]func(){}, restored: map[port.TabID]bool{}}
	for _, tab := range tabs {
		m.open[tab] = true
	}

	return m
}

func (m *holdsModel) held(tab port.TabID) bool { return len(m.fills[tab]) > 0 || m.restored[tab] }

func (m *holdsModel) heldTabs() []port.TabID {
	return slices.DeleteFunc(slices.Clone(m.tabs), func(tab port.TabID) bool { return !m.held(tab) })
}

// hold is a fill into tab, which holds it before it writes.
func (m *holdsModel) hold(t *testing.T, tab port.TabID) {
	t.Helper()

	release, err := m.h.hold(tab)
	if err != nil {
		t.Fatalf("hold(%q): %v", tab, err)
	}

	m.fills[tab] = append(m.fills[tab], release)
}

// giveBack is one of the fills into tab giving its hold back, having written
// nothing.
func (m *holdsModel) giveBack(rng *rand.Rand, tab port.TabID) {
	if n := len(m.fills[tab]); n > 0 {
		i := rng.IntN(n)
		m.fills[tab][i]()
		m.fills[tab] = slices.Delete(m.fills[tab], i, i+1)
	}
}

// checkpoint is a checkpoint and a restore from it.
func (m *holdsModel) checkpoint() {
	saved := m.h.tabs()

	m.h.restore(saved)

	m.fills, m.restored = map[port.TabID][]func(){}, map[port.TabID]bool{}
	for _, tab := range saved {
		m.restored[tab] = true
	}
}

// list is a listing of the open tabs that fails, or shows them, or shows
// them but one that a fill held while the listing ran, as a listing taken a
// moment before that tab opened does. A listing that succeeds ends the hold
// of each tab held when it began that it does not show.
func (m *holdsModel) list(t *testing.T, rng *rand.Rand) {
	t.Helper()

	var (
		atStart = m.heldTabs()
		kind    = rng.IntN(3)
		during  port.TabID
	)

	if kind == 2 {
		during = m.unheldOpenTab()
	}

	m.h.endClosed(func() ([]port.TabID, error) {
		listed := slices.DeleteFunc(slices.Clone(m.tabs), func(tab port.TabID) bool { return !m.open[tab] || tab == during })

		if during != "" {
			m.hold(t, during)
		}

		if kind == 0 {
			return listed, errors.New("the browser did not answer")
		}

		return listed, nil
	})

	if kind == 0 {
		return
	}

	for _, tab := range atStart {
		if !m.open[tab] {
			m.fills[tab], m.restored[tab] = nil, false
		}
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

	switch rng.IntN(6) {
	case 0:
		if m.open[tab] {
			m.hold(t, tab)
		}
	case 1:
		m.giveBack(rng, tab)
	case 2:
		m.open[tab] = false
	case 3:
		m.list(t, rng)
	case 4:
		m.checkpoint()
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

	if got, want := m.h.tabs(), m.heldTabs(); !slices.Equal(got, want) {
		t.Fatalf("step %d: tabs() = %q, want %q", step, got, want)
	}

	anyHeld := len(m.heldTabs()) > 0
	if m.h.refuses() != anyHeld || m.h.refuses("") != anyHeld || m.h.refuses(m.tabs[0], "") != anyHeld {
		t.Fatalf("step %d: a read of an unknown tab is refused = %v, want %v", step, !anyHeld, anyHeld)
	}

	a, b := m.tabs[rng.IntN(len(m.tabs))], m.tabs[rng.IntN(len(m.tabs))]
	if got, want := m.h.refuses(a, b), m.held(a) || m.held(b); got != want {
		t.Fatalf("step %d: refuses(%q, %q) = %v, want %v", step, a, b, got, want)
	}
}

// TestTabHolds_randomRuns: a tab's hold ends in two ways and no other: the
// fill that took the hold gives it back, having written nothing, or a
// listing of the open tabs that began after the hold no longer shows the tab.
// Whatever else happens, a held tab is refused, and a tab nothing holds is
// not, and a read that covers several tabs, or an unknown one, is refused
// when any tab it covers is held. The oracle is the test's own bookkeeping
// of the holds that stand.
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

	h.restore([]port.TabID{"", "a"})

	if got := h.tabs(); !slices.Equal(got, []port.TabID{"a"}) {
		t.Errorf("tabs after a restore of the zero TabID and a = %q, want a alone", got)
	}
}
