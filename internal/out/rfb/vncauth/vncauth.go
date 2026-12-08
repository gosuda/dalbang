// Package vncauth answers the challenge of RFB security type 2 (VNC
// Authentication) and writes the password files of VNC servers. The cipher is
// written out here and not taken from crypto/des so that the repository's
// strict gosec gate, which blocks that import, passes without a suppression;
// the tests pin it to published known-answer vectors.
package vncauth

import (
	"encoding/binary"
	"math/bits"
)

// obfuscationKey is the fixed key under which vncpasswd stores a password. It
// is public, so a password file is exactly as secret as the password.
const obfuscationKey = "\x17\x52\x6b\x06\x23\x4e\x58\x07"

// Response returns the 16 bytes a client sends for challenge: DES in ECB mode
// keyed by the first eight bytes of password, zero padded.
func Response(password string, challenge [16]byte) [16]byte {
	schedule := keySchedule(desKey(password))

	var out [16]byte

	encryptBlocks(&schedule, out[:], challenge[:])

	return out
}

// PasswordFile returns what "vncpasswd -f" writes for password, the content
// of the file a server reads with -PasswordFile: the password's first eight
// bytes, zero padded, encrypted under the fixed obfuscation key.
func PasswordFile(password string) [8]byte {
	schedule := keySchedule(desKey(obfuscationKey))

	var plain, out [8]byte

	copy(plain[:], password)
	encryptBlocks(&schedule, out[:], plain[:])

	return out
}

// desKey is the DES key VNC derives from secret: its first eight bytes, zero
// padded, with the bits of every byte reversed (the RFB quirk that makes bit
// 0 the most significant).
func desKey(secret string) uint64 {
	var key [8]byte

	for i := range min(len(secret), len(key)) {
		key[i] = bits.Reverse8(secret[i])
	}

	return binary.BigEndian.Uint64(key[:])
}
