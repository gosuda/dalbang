package webpush

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// recordSize is the "rs" of every message: one record of the 4096 bytes a
// push service must carry (RFC 8291 section 4), which the padding delimiter
// and the tag always fit under for a payload of port.MaxPushPayload.
const recordSize = 4096

const (
	saltBytes = 16
	tagBytes  = 16
	// pointBytes is an uncompressed P-256 point, the whole "keyid" of the
	// header (RFC 8291 section 4).
	pointBytes = 65
	// paddingDelimiter ends the plaintext of the last, and only, record
	// (RFC 8188 section 2).
	paddingDelimiter = 0x02
)

// receiver is the browser a push is encrypted to: its P-256 point and its
// authentication secret.
type receiver struct {
	public, auth []byte
}

// seal encrypts payload to to, with a fresh ephemeral key and salt.
func seal(payload []byte, to receiver) ([]byte, error) {
	ephemeral, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}

	salt := make([]byte, saltBytes)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}

	return encrypt(payload, to, ephemeral, salt)
}

// encrypt is the aes128gcm content coding of payload to to, in one record:
// the 86-byte header of salt, record size and the application server's
// public key as, then the sealed payload with its padding delimiter.
func encrypt(payload []byte, to receiver, as *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	gcm, nonce, err := contentCipher(to, as, salt)
	if err != nil {
		return nil, err
	}

	asPublic := as.PublicKey().Bytes()

	header := make([]byte, 0, len(salt)+4+1+pointBytes)
	header = append(header, salt...)
	header = binary.BigEndian.AppendUint32(header, recordSize)
	header = append(header, pointBytes)
	header = append(header, asPublic...)

	plain := append(append(make([]byte, 0, len(payload)+1), payload...), paddingDelimiter)
	if len(header)+len(plain)+tagBytes > recordSize {
		return nil, errors.New("the payload does not fit in one record")
	}

	return gcm.Seal(header, nonce, plain, nil), nil
}

// contentCipher derives the content encryption key and nonce as RFC 8291
// section 3.4 does: the ECDH secret of as and to's point, combined with
// to's authentication secret, then HKDF with the salt.
func contentCipher(to receiver, as *ecdh.PrivateKey, salt []byte) (cipher.AEAD, []byte, error) {
	ua, err := ecdh.P256().NewPublicKey(to.public)
	if err != nil {
		return nil, nil, fmt.Errorf("the subscription's p256dh is no P-256 point: %w", err)
	}

	shared, err := as.ECDH(ua)
	if err != nil {
		return nil, nil, err
	}

	keyInfo := "WebPush: info\x00" + string(to.public) + string(as.PublicKey().Bytes())

	ikm, err := hkdf.Key(sha256.New, shared, to.auth, keyInfo, sha256.Size)
	if err != nil {
		return nil, nil, err
	}

	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, nil, err
	}

	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, nil, err
	}

	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, nil, err
	}

	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, nil, err
	}

	gcm, err := cipher.NewGCM(block)

	return gcm, nonce, err
}

// tokenLifetime is how far ahead a VAPID token's "exp" lies: within the 24
// hours RFC 8292 section 2 allows, with room for a push service's clock to
// run ahead of the server's.
const tokenLifetime = 12 * time.Hour

// vapidAuthorization returns the Authorization header of RFC 8292 section 3
// for a push to audience, the push resource's origin: an ES256 JWT that
// names audience, expires tokenLifetime after now and names subject, and
// the server's public key.
func vapidAuthorization(key port.PushKey, audience, subject string, now time.Time) (string, error) {
	private, err := key.Private()
	if err != nil {
		return "", err
	}

	public, err := key.Public()
	if err != nil {
		return "", err
	}

	header, err := json.Marshal(struct {
		Typ string `json:"typ"`
		Alg string `json:"alg"`
	}{Typ: "JWT", Alg: "ES256"})
	if err != nil {
		return "", err
	}

	claims, err := json.Marshal(struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}{Aud: audience, Exp: now.Add(tokenLifetime).Unix(), Sub: subject})
	if err != nil {
		return "", err
	}

	signing := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(claims)

	signature, err := signES256(private, signing)
	if err != nil {
		return "", err
	}

	return "vapid t=" + signing + "." + base64.RawURLEncoding.EncodeToString(signature) + ", k=" + public, nil
}

// signES256 signs input as JWS ES256 does (RFC 7518 section 3.4): R and S,
// each as 32 big-endian bytes, not the ASN.1 form crypto/ecdsa writes.
func signES256(key *ecdsa.PrivateKey, input string) ([]byte, error) {
	digest := sha256.Sum256([]byte(input))

	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return nil, err
	}

	signature := make([]byte, 64)
	r.FillBytes(signature[:32])
	s.FillBytes(signature[32:])

	return signature, nil
}
