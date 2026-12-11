package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"time"

	"filippo.io/age"

	"gosuda.org/dalbang/internal/port"
)

// errNoVault refuses the vault on a server started without its identity.
var errNoVault = fmt.Errorf("the server has no vault identity: %w", port.ErrUnavailable)

// keyring holds the server's identity, which wraps every account's own age
// identity. Storage keeps an account identity only wrapped, so the values
// and checkpoints sealed to it open only on a server that holds this one.
type keyring struct {
	server *age.HybridIdentity
	// deployment returns the secrets of the deployment's own that every
	// account's scrubber masks: Channels.Secrets.
	deployment func() []port.Secret
}

// deployed returns the secrets of the deployment's own as they are now.
func (k keyring) deployed() []port.Secret {
	if k.deployment == nil {
		return nil
	}

	return k.deployment()
}

// account returns account's identity, made and stored, wrapped, on first
// use. Serializable transactions make two first uses store one.
func (k keyring) account(ctx context.Context, tx port.RepoTx, account port.AccountID) (*age.HybridIdentity, error) {
	if k.server == nil {
		return nil, errNoVault
	}

	rec, err := tx.AccountKey(ctx, account)

	switch {
	case errors.Is(err, port.ErrNotFound):
		return k.create(ctx, tx, account)
	case err != nil:
		return nil, err
	}

	plain, err := open(rec.Wrapped, k.server)
	if err != nil {
		return nil, fmt.Errorf("open the vault key of %s: %w: %w", account, errKeyLocked, err)
	}
	defer clear(plain)

	return age.ParseHybridIdentity(string(plain))
}

func (k keyring) create(ctx context.Context, tx port.RepoTx, account port.AccountID) (*age.HybridIdentity, error) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		return nil, err
	}

	wrapped, err := seal([]byte(id.String()), k.server.Recipient())
	if err != nil {
		return nil, err
	}

	err = tx.CreateAccountKey(ctx, port.AccountKeyRecord{Account: account, Wrapped: wrapped, CreatedAt: time.Now()})
	if err != nil {
		return nil, err
	}

	return id, nil
}

// errKeyLocked marks an account key the server's vault identity does not
// open, as after the operator replaced vault.key.
var errKeyLocked = errors.New("the server's vault identity does not open this account's key; " +
	"restore the vault.key the account's data was made with")

// lockedSealer is the sealer of a computer whose account key is locked: it
// seals and opens nothing, so the computer boots cold from its volumes and
// hibernates without a checkpoint rather than not running at all.
type lockedSealer struct{ err error }

func (s lockedSealer) Seal(io.Writer) (io.WriteCloser, error) { return nil, s.err }

func (s lockedSealer) Open(io.Reader) (io.Reader, error) { return nil, s.err }

// checkpoints returns the sealer of owner's checkpoints.
func (k keyring) checkpoints(ctx context.Context, repo port.Repo, owner port.AccountID) (port.CheckpointSealer, error) {
	var id *age.HybridIdentity

	err := repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		id, err = k.account(ctx, tx, owner)

		return err
	})
	if err != nil {
		return nil, fmt.Errorf("the checkpoint key of %s: %w", owner, err)
	}

	return checkpointSealer{id}, nil
}

// checkpointSealer seals one account's checkpoints with age's STREAM
// encryption to its identity. Each checkpoint gets a fresh file key, so two
// accounts' checkpoints share no ciphertext even when their plaintext is
// alike.
type checkpointSealer struct {
	id *age.HybridIdentity
}

func (s checkpointSealer) Seal(dst io.Writer) (io.WriteCloser, error) {
	return age.Encrypt(dst, s.id.Recipient())
}

func (s checkpointSealer) Open(src io.Reader) (io.Reader, error) {
	return age.Decrypt(src, s.id)
}

// seal encrypts plain to to as one age file.
func seal(plain []byte, to age.Recipient) (port.Sealed, error) {
	var b bytes.Buffer

	w, err := age.Encrypt(&b, to)
	if err != nil {
		return nil, err
	}

	if _, err := w.Write(plain); err != nil {
		return nil, err
	}

	if err := w.Close(); err != nil {
		return nil, err
	}

	return b.Bytes(), nil
}

// open decrypts sealed with id. The caller clears what it returns once it
// is done with it.
func open(sealed port.Sealed, id age.Identity) ([]byte, error) {
	r, err := age.Decrypt(bytes.NewReader(sealed), id)
	if err != nil {
		return nil, err
	}

	return io.ReadAll(r)
}

// sealValues seals values to id as a list of fields, each its name and its
// value, both as length:bytes, in the order of the field names. The
// plaintext lives only in a buffer cleared before sealValues returns.
func sealValues(values port.VaultValues, id *age.HybridIdentity) (port.Sealed, error) {
	fields := slices.Sorted(maps.Keys(values))

	// Sized up front, so no append leaves an uncleared copy behind.
	size := 0
	for _, field := range fields {
		_ = values[field].Use(func(v []byte) error {
			size += 2*maxLengthDigits + len(field) + len(v)

			return nil
		})
	}

	plain := make([]byte, 0, size)
	defer func() { clear(plain[:cap(plain)]) }()

	for _, field := range fields {
		plain = appendPart(plain, []byte(field))

		err := values[field].Use(func(v []byte) error {
			plain = appendPart(plain, v)

			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	return seal(plain, id.Recipient())
}

// maxLengthDigits bounds the prefix appendPart writes: the decimal length of
// a part and its colon.
const maxLengthDigits = 21

func appendPart(b, part []byte) []byte {
	b = strconv.AppendInt(b, int64(len(part)), 10)

	return append(append(b, ':'), part...)
}

var errValuesEncoding = errors.New("the vault values are not in the encoding sealValues writes")

// openValues reverses sealValues.
func openValues(sealed port.Sealed, id *age.HybridIdentity) (port.VaultValues, error) {
	plain, err := open(sealed, id)
	if err != nil {
		return nil, fmt.Errorf("open vault values: %w", err)
	}
	defer clear(plain)

	values := port.VaultValues{}

	for rest := plain; len(rest) > 0; {
		field, next, ok := cutPart(rest)
		if !ok {
			return nil, errValuesEncoding
		}

		value, next, ok := cutPart(next)
		if !ok {
			return nil, errValuesEncoding
		}

		values[port.VaultField(field)] = port.NewSecret(value)
		rest = next
	}

	return values, nil
}

// errUnmaskable refuses a secret shorter than port.MinMaskedBytes for a use
// whose answer can reach the bot, as a mail server's, an MCP server's or an
// authorization server's can: the scrubber leaves such a value out
// (newScrubber), so an answer that echoed it would show it unmasked. Only a
// page fill takes one, under a hold on the tabs it reached (tabHolds).
var errUnmaskable = fmt.Errorf("a value shorter than %d bytes is too short to keep out of the bot's view", port.MinMaskedBytes)

// maskable fails with errUnmaskable when one of secrets is shorter than
// port.MinMaskedBytes and not empty: an empty one, such as a public
// client's secret, sends nothing.
func maskable(secrets ...port.Secret) error {
	for _, s := range secrets {
		err := s.Use(func(v []byte) error {
			if len(v) > 0 && len(v) < port.MinMaskedBytes {
				return errUnmaskable
			}

			return nil
		})
		if err != nil {
			return err
		}
	}

	return nil
}

// openForUse opens field of sealed, a vault item's values, for a use other
// than a page fill: it fails with errUnmaskable when the value is too short
// to mask.
func openForUse(sealed port.Sealed, id *age.HybridIdentity, field port.VaultField) (port.Secret, error) {
	values, err := openValues(sealed, id)
	if err != nil {
		return port.Secret{}, err
	}

	if err := maskable(values[field]); err != nil {
		return port.Secret{}, err
	}

	return values[field], nil
}

// cutPart splits b after the one part appendPart wrote first.
func cutPart(b []byte) (part, rest []byte, ok bool) {
	length, rest, ok := bytes.Cut(b, []byte(":"))
	if !ok {
		return nil, nil, false
	}

	n, err := strconv.Atoi(string(length))
	if err != nil || n < 0 || n > len(rest) {
		return nil, nil, false
	}

	return rest[:n], rest[n:], true
}
