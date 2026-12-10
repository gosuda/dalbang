package app

import "gosuda.org/dalbang/internal/port"

// MaxMemoryContextRunes bounds the text of the entries a turn reads past
// its bot's preferences, rules and newest work log.
const MaxMemoryContextRunes = maxMemoryContextRunes

// RecallFrom returns the memory part of a turn's instructions that entries,
// a bot's memory oldest first, make, and whether it taints the turn.
func RecallFrom(entries []port.MemoryEntry) (string, bool, error) {
	r, err := recallFrom(entries, memoryHeader)

	return r.text, r.untrusted, err
}
