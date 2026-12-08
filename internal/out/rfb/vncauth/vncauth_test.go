package vncauth_test

import (
	"encoding/hex"
	"math/bits"
	"testing"

	"gosuda.org/dalbang/internal/out/rfb/vncauth"
)

func unhex(t *testing.T, s string) []byte {
	t.Helper()

	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("bad test vector %q: %v", s, err)
	}

	return b
}

// challengeOf repeats block twice, so one answer checks both DES blocks.
func challengeOf(block []byte) [16]byte {
	var c [16]byte

	copy(c[:8], block)
	copy(c[8:], block)

	return c
}

// TestResponse_publishedDES feeds published DES vectors through Response.
// Response bit-reverses the password into the key, so the password here is the
// bit-reversed DES key and the vectors come out unchanged.
func TestResponse_publishedDES(t *testing.T) {
	vectors := []struct{ key, plain, cipher string }{
		{"133457799BBCDFF1", "0123456789ABCDEF", "85e813540f0ab405"},
		{"0E329232EA6D0D73", "8787878787878787", "0000000000000000"},
		{"0101010101010101", "0000000000000000", "8ca64de9c1b123a7"},
		{"0101010101010101", "8000000000000000", "95f8a5e5dd31d900"},
		{"0101010101010101", "4000000000000000", "dd7f121ca5015619"},
		{"0101010101010101", "2000000000000000", "2e8653104f3834ea"},
	}

	for _, v := range vectors {
		t.Run(v.key+"/"+v.plain, func(t *testing.T) {
			key := unhex(t, v.key)
			password := make([]byte, len(key))

			for i, b := range key {
				password[i] = bits.Reverse8(b)
			}

			got := vncauth.Response(string(password), challengeOf(unhex(t, v.plain)))
			want := challengeOf(unhex(t, v.cipher))

			if got != want {
				t.Errorf("got %x, want %x", got, want)
			}
		})
	}
}

// TestResponse_vncVectors pins whole challenge/response pairs, computed with
// the standard library's crypto/des in a throwaway program, so the key
// derivation (bit reversal, zero padding, truncation) is checked end to end.
func TestResponse_vncVectors(t *testing.T) {
	vectors := []struct{ name, password, challenge, response string }{
		{"short", "password", "000102030405060708090a0b0c0d0e0f", "b866924125c8eebb9debc1db61c538e2"},
		{"mixed", "secret", "f0e1d2c3b4a5968778695a4b3c2d1e0f", "53adb6ba5930f99bd9d8454d317d0340"},
		{"empty", "", "00000000000000000000000000000000", "8ca64de9c1b123a78ca64de9c1b123a7"},
		{"truncated", "longerthaneight", "ffffffffffffffffffffffffffffffff", "5fa201caecb512385fa201caecb51238"},
	}

	for _, v := range vectors {
		t.Run(v.name, func(t *testing.T) {
			var challenge [16]byte

			copy(challenge[:], unhex(t, v.challenge))

			got := vncauth.Response(v.password, challenge)
			if want := hex.EncodeToString(got[:]); want != v.response {
				t.Errorf("Response(%q) = %s, want %s", v.password, want, v.response)
			}
		})
	}
}

// TestResponse_ignoresPasswordPastEightBytes guards the RFB rule that only
// the first eight bytes of the password count.
func TestResponse_ignoresPasswordPastEightBytes(t *testing.T) {
	challenge := challengeOf(unhex(t, "0123456789abcdef"))

	if vncauth.Response("12345678", challenge) != vncauth.Response("12345678-and-more", challenge) {
		t.Error("bytes past the eighth changed the response")
	}

	if vncauth.Response("12345678", challenge) == vncauth.Response("12345679", challenge) {
		t.Error("the eighth byte did not change the response")
	}
}

// TestPasswordFile_matchesVncpasswd pins the output of "vncpasswd -f" from
// TigerVNC 1.13.1 in the desktop image, run through exec on passwords drawn
// with crypto/rand.Text; the six-byte one checks the zero padding.
func TestPasswordFile_matchesVncpasswd(t *testing.T) {
	vectors := []struct{ password, file string }{
		{"5RWPHQIM", "50877656ec017321"},
		{"5YQYY7", "736701e2369699a2"},
	}

	for _, v := range vectors {
		t.Run(v.password, func(t *testing.T) {
			got := vncauth.PasswordFile(v.password)
			if hex.EncodeToString(got[:]) != v.file {
				t.Errorf("PasswordFile(%q) = %x, want %s", v.password, got, v.file)
			}
		})
	}
}
