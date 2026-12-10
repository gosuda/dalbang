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
// (port.MinMaskedBytes) into, and the one owner of it. A held tab shows the
// model nothing, neither text, title nor address, since a value on the tab
// can leave by any of them and no mask can hide it there.
//
// A tab leaves the set only when it closes. A navigation of the tab, of
// another tab or of the whole browser is no way out: a page that shows the
// value again, or a step back that restores it, lives in the same tab, and a
// tab keeps its port.TabID through each of them.
type tabHolds struct {
	mu sync.Mutex
	// fills counts the fills whose hold of each tab stands, so a fill that
	// wrote nothing gives back its own hold and no other.
	// +checklocks:mu
	fills map[port.TabID]int
}

// hold holds tab for a fill about to write into it, and returns what gives
// the hold back, for a fill that wrote nothing. It refuses the zero TabID.
func (h *tabHolds) hold(tab port.TabID) (release func(), err error) {
	if tab == "" {
		return nil, errNoTab
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	if h.fills == nil {
		h.fills = map[port.TabID]int{}
	}

	h.fills[tab]++

	return func() { h.release(tab) }, nil
}

func (h *tabHolds) release(tab port.TabID) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.fills[tab] > 1 {
		h.fills[tab]--
	} else {
		delete(h.fills, tab)
	}
}

// refuses reports whether a read that covers read must be refused: when any
// tab it covers is held. A read whose tab is unknown, as a failed read's is,
// covers every tab, so it is refused while any tab is held; naming no tab,
// or the zero TabID, is that.
func (h *tabHolds) refuses(read ...port.TabID) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	if len(read) == 0 || slices.Contains(read, "") {
		return len(h.fills) > 0
	}

	for _, tab := range read {
		if _, held := h.fills[tab]; held {
			return true
		}
	}

	return false
}

// tabs returns the held tabs, for a checkpoint to keep.
func (h *tabHolds) tabs() []port.TabID {
	h.mu.Lock()
	defer h.mu.Unlock()

	return slices.Sorted(maps.Keys(h.fills))
}

// restore makes tabs, the held tabs a checkpoint kept, all that the computer
// restored from it holds.
func (h *tabHolds) restore(tabs []port.TabID) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.fills = make(map[port.TabID]int, len(tabs))

	for _, tab := range tabs {
		if tab != "" {
			h.fills[tab] = 1
		}
	}
}

// endClosed ends the hold of each tab held when it was called that open does
// not list, since that tab has closed. A hold taken while open runs stays,
// and a list that fails ends nothing.
func (h *tabHolds) endClosed(open func() ([]port.TabID, error)) {
	held := h.tabs()
	if len(held) == 0 {
		return
	}

	listed, err := open()
	if err != nil {
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	for _, tab := range held {
		if !slices.Contains(listed, tab) {
			delete(h.fills, tab)
		}
	}
}
