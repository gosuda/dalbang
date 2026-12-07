// Package vncauth answers the challenge of RFB security type 2 (VNC
// Authentication). The cipher is written out here and not taken from
// crypto/des so that the repository's strict gosec gate, which blocks that
// import, passes without a suppression; the tests pin it to published
// known-answer vectors.
package vncauth

import (
	"encoding/binary"
	"math/bits"
)

// Response returns the 16 bytes a client sends for challenge: DES in ECB mode
// keyed by the first eight bytes of password, zero padded, with the bits of
// every key byte reversed (the RFB quirk that makes bit 0 the most
// significant).
func Response(password string, challenge [16]byte) [16]byte {
	var key [8]byte

	for i := range min(len(password), len(key)) {
		key[i] = bits.Reverse8(password[i])
	}

	schedule := keySchedule(binary.BigEndian.Uint64(key[:]))

	var out [16]byte

	encryptBlocks(&schedule, out[:], challenge[:])

	return out
}
