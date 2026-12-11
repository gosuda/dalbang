package app

import (
	"errors"
	"maps"
	"slices"
	"sync"

	"gosuda.org/dalbang/internal/port"
)

// errNoTab refuses a fill whose tab the browser did not name: a hold cannot
// stand on a tab that nothing names.
var errNoTab = errors.New("the browser named no tab for the page in front, so the fill's value could not be held back")

// tabHolds is the set of tabs that a fill wrote a value too short to mask
// (port.MinMaskedBytes) into, or whose submit may have shown it in, and the one
// owner of it. A held tab shows the model nothing, neither text, title nor
// address, since a value on the tab can leave by any of them and no mask can
// hide it there.
//
// A tab leaves the set only when it closes. A navigation of the tab, of
// another tab or of the whole browser is no way out: a page that shows the
// value again, or a step back that restores it, lives in the same tab, and a
// tab keeps its port.TabID through each of them. A closed tab stays held for
// every read that names it, since that read may have been made while the tab
// was open; its hold ends only for a read that names no tab and for a
// checkpoint.
//
// A checkpoint saved before tabs were kept names the sites a fill held and no
// tab (port.ComputerRecord.HeldSites), and so does a fill whose tabs the
// browser could not list. Until a listing of the open tabs names them, every
// tab is held and every read is refused.
type tabHolds struct {
	mu sync.Mutex
	// +checklocks:mu
	held map[port.TabID]tabHold
	// unnamed are the sites of the holds that name no tab; while there are
	// any, every tab is held.
	// +checklocks:mu
	unnamed []string
}

// tabHold is what stands on one held tab.
type tabHold struct {
	// fills counts the holds that stand, so a fill that wrote nothing gives
	// back its own hold and no other.
	fills int
	// closed is whether a listing that began while the tab was held no longer
	// showed it.
	closed bool
}

// hold holds tab for a fill about to write into it, and returns what gives
// the hold back, for a fill that wrote nothing. It refuses the zero TabID.
func (h *tabHolds) hold(tab port.TabID) (release func(), err error) {
	if tab == "" {
		return nil, errNoTab
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	h.holdLocked(tab)

	return func() { h.release(tab) }, nil
}

// holdReachable holds each of tabs until it closes, as the tabs that a fill's
// submit could have shown its value in, which no fill gives back.
func (h *tabHolds) holdReachable(tabs []port.TabID) {
	h.mu.Lock()
	defer h.mu.Unlock()

	for _, tab := range tabs {
		if tab != "" {
			h.holdLocked(tab)
		}
	}
}

// holdUnlisted holds every tab on behalf of sites, the sites of a fill whose
// tabs the browser did not list, until a listing names the tabs.
func (h *tabHolds) holdUnlisted(sites []string) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.unnamed = append(h.unnamed, sites...)
}

// holdLocked adds a hold to tab, which is open, since it was just written to
// or listed.
//
// +checklocks:h.mu
func (h *tabHolds) holdLocked(tab port.TabID) {
	if h.held == nil {
		h.held = map[port.TabID]tabHold{}
	}

	h.held[tab] = tabHold{fills: h.held[tab].fills + 1}
}

func (h *tabHolds) release(tab port.TabID) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if hold := h.held[tab]; hold.fills > 1 {
		hold.fills--
		h.held[tab] = hold
	} else {
		delete(h.held, tab)
	}
}

// refuses reports whether a read that covers read must be refused: when any
// tab it covers is held, closed or not. A read whose tab is unknown, as a
// failed read's is, covers every tab, so it is refused while any tab that is
// open is held; naming no tab, or the zero TabID, is that.
func (h *tabHolds) refuses(read ...port.TabID) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	if len(h.unnamed) > 0 {
		return true
	}

	if len(read) == 0 || slices.Contains(read, "") {
		return len(h.openLocked()) > 0
	}

	for _, tab := range read {
		if _, held := h.held[tab]; held {
			return true
		}
	}

	return false
}

// open returns the held tabs that no listing showed closed, and whether
// unnamed sites hold every tab.
func (h *tabHolds) open() (tabs []port.TabID, unnamed bool) {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.openLocked(), len(h.unnamed) > 0
}

// +checklocks:h.mu
func (h *tabHolds) openLocked() []port.TabID {
	var tabs []port.TabID

	for _, tab := range slices.Sorted(maps.Keys(h.held)) {
		if !h.held[tab].closed {
			tabs = append(tabs, tab)
		}
	}

	return tabs
}

// checkpoint returns what a checkpoint keeps of the holds: the held tabs that
// are open, or, while unnamed sites hold every tab, those sites alone, since a
// tab named beside them would stand for them on the next restore.
func (h *tabHolds) checkpoint() (tabs []port.TabID, sites []string) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if len(h.unnamed) > 0 {
		return nil, slices.Clone(h.unnamed)
	}

	return h.openLocked(), nil
}

// restore makes tabs, the held tabs a checkpoint kept, all that the computer
// restored from it holds, or every tab when the checkpoint names sites and
// no tab.
func (h *tabHolds) restore(tabs []port.TabID, sites []string) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.held = make(map[port.TabID]tabHold, len(tabs))
	h.unnamed = nil

	for _, tab := range tabs {
		if tab != "" {
			h.held[tab] = tabHold{fills: 1}
		}
	}

	if len(tabs) == 0 {
		h.unnamed = slices.Clone(sites)
	}
}

// reconcile marks closed each tab held and open when it was called that open
// does not list, since that tab has closed. A hold taken while open runs
// stays, and a list that fails marks nothing. When open lists the tabs while
// unnamed sites hold every tab, each tab it lists is held from then on, and
// reconcile reports true, so the read that asked is refused whatever tab it
// read.
func (h *tabHolds) reconcile(open func() ([]port.TabID, error)) (settled bool) {
	held, unnamed := h.open()
	if len(held) == 0 && !unnamed {
		return false
	}

	listed, err := open()
	if err != nil {
		return false
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	h.markClosedLocked(held, listed)

	return h.settleLocked(listed)
}

// markClosedLocked marks closed each of held that listed does not show.
//
// +checklocks:h.mu
func (h *tabHolds) markClosedLocked(held, listed []port.TabID) {
	for _, tab := range held {
		if hold, ok := h.held[tab]; ok && !slices.Contains(listed, tab) {
			hold.closed = true
			h.held[tab] = hold
		}
	}
}

// settleLocked holds each tab of listed, the open tabs, in place of unnamed
// sites, and reports whether there were any.
//
// +checklocks:h.mu
func (h *tabHolds) settleLocked(listed []port.TabID) bool {
	if len(h.unnamed) == 0 {
		return false
	}

	for _, tab := range listed {
		if tab != "" {
			h.holdLocked(tab)
		}
	}

	h.unnamed = nil

	return true
}
