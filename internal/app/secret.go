package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"runtime"
	"strings"

	"golang.org/x/crypto/argon2"
	"golang.org/x/sync/semaphore"

	"gosuda.org/dalbang/internal/port"
)

const tokenBytes = 32

// newToken returns a fresh random token and the hash storage keeps of it.
func newToken() (string, port.TokenHash) {
	b := make([]byte, tokenBytes)
	_, _ = rand.Read(b)
	token := base64.RawURLEncoding.EncodeToString(b)

	return token, hashToken(token)
}

func hashToken(token string) port.TokenHash {
	return sha256.Sum256([]byte(token))
}

// New passwords use OWASP's first argon2id configuration (Password Storage
// Cheat Sheet): 19 MiB of memory, two passes, one lane.
const (
	memoryKiB = 19456
	passes    = 2
	lanes     = 1
	saltBytes = 16
	keyBytes  = 32
)

// A stored hash outside these bounds is corrupt. The floors are RFC 9106's
// (argon2.IDKey panics on zero passes or lanes), and the memory ceiling is
// its largest recommended setting, 2 GiB, so a corrupt row cannot make one
// verification allocate more.
const (
	minSaltBytes = 8
	maxMemoryKiB = 2 << 20
	phcPrefix    = "$argon2id$v=19$"
)

var errMalformedHash = errors.New("stored password hash is not argon2id in PHC form")

// passwords hashes and verifies passwords with argon2id, at most
// GOMAXPROCS runs at once. Each run holds its whole memory cost, 19 MiB for
// a new hash, so without the bound a burst of requests could exhaust memory.
type passwords struct {
	slots *semaphore.Weighted
}

func newPasswords() passwords {
	return passwords{slots: semaphore.NewWeighted(int64(runtime.GOMAXPROCS(0)))}
}

func (p passwords) hash(ctx context.Context, password string) (port.PasswordHash, error) {
	params := storedPassword{memoryKiB: memoryKiB, passes: passes, lanes: lanes, salt: make([]byte, saltBytes)}
	_, _ = rand.Read(params.salt)

	key, err := p.idKey(ctx, password, params)
	if err != nil {
		return "", err
	}

	return encodePassword(params.salt, key), nil
}

func encodePassword(salt, key []byte) port.PasswordHash {
	return port.PasswordHash(phcPrefix + fmt.Sprintf("m=%d,t=%d,p=%d$%s$%s", memoryKiB, passes, lanes,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)))
}

// verify derives a key from password with the cost and salt stored in h, so
// hashes made under older costs still verify.
func (p passwords) verify(ctx context.Context, h port.PasswordHash, password string) (bool, error) {
	stored, err := parsePassword(h)
	if err != nil {
		return false, err
	}

	key, err := p.idKey(ctx, password, stored)
	if err != nil {
		return false, err
	}

	return subtle.ConstantTimeCompare(key, stored.key) == 1, nil
}

// idKey derives the argon2id key of password under the cost and salt of
// params once a slot is free. A caller whose ctx ends first gets
// ErrUnavailable, which tells a client to retry.
func (p passwords) idKey(ctx context.Context, password string, params storedPassword) ([]byte, error) {
	if err := p.slots.Acquire(ctx, 1); err != nil {
		return nil, fmt.Errorf("wait for an argon2id slot: %w: %w", port.ErrUnavailable, context.Cause(ctx))
	}

	defer p.slots.Release(1)

	return argon2.IDKey([]byte(password), params.salt, params.passes, params.memoryKiB, params.lanes, keyBytes), nil
}

type storedPassword struct {
	memoryKiB uint32
	passes    uint32
	lanes     uint8
	salt      []byte
	key       []byte
}

// parsePassword accepts only the canonical PHC form that encodePassword
// writes, with any cost within bounds.
func parsePassword(h port.PasswordHash) (storedPassword, error) {
	rest, isArgon2id := strings.CutPrefix(string(h), phcPrefix)
	cost, encoded, _ := strings.Cut(rest, "$")
	salt64, key64, _ := strings.Cut(encoded, "$")

	p, costErr := parseCost(cost)
	salt, saltErr := base64.RawStdEncoding.Strict().DecodeString(salt64)
	key, keyErr := base64.RawStdEncoding.Strict().DecodeString(key64)

	if !isArgon2id || costErr != nil || saltErr != nil || keyErr != nil || len(salt) < minSaltBytes || len(key) != keyBytes {
		return storedPassword{}, errMalformedHash
	}

	p.salt, p.key = salt, key

	return p, nil
}

func parseCost(s string) (storedPassword, error) {
	var p storedPassword

	_, err := fmt.Sscanf(s, "m=%d,t=%d,p=%d", &p.memoryKiB, &p.passes, &p.lanes)

	switch {
	case err != nil, s != fmt.Sprintf("m=%d,t=%d,p=%d", p.memoryKiB, p.passes, p.lanes):
		return storedPassword{}, errMalformedHash
	case p.passes < 1, p.lanes < 1, p.memoryKiB < 8*uint32(p.lanes), p.memoryKiB > maxMemoryKiB:
		return storedPassword{}, errMalformedHash
	default:
		return p, nil
	}
}
