package port

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// AppRedirect is where dalbang, as the authorization server of its own
// native apps (RFC 8252), sends the system browser back with a sign-in code.
// Two forms exist, and Validate refuses every other: AppSchemeRedirect, the
// private-use scheme the Android, iOS and macOS builds claim; and the
// loopback form http://127.0.0.1:<port>/oauth/callback or
// http://[::1]:<port>/oauth/callback, on any port, that the Windows and Linux
// builds listen on for the one redirect (RFC 8252 section 7.3). The scheme is
// not dalbang:, which the deep links of app_links own, because AppAuth's
// Android receiver claims every URI of the scheme it is given.
type AppRedirect string

// AppSchemeRedirect is the redirect of the builds that claim a private-use
// scheme, in the reverse-domain form RFC 8252 section 7.1 asks for.
const AppSchemeRedirect AppRedirect = "org.gosuda.dalbang:/oauth/callback"

const appCallbackPath = "/oauth/callback"

// Validate accepts AppSchemeRedirect and the loopback form exactly as
// written above: no other host, such as localhost, which a resolver may
// send elsewhere; no user, query or fragment; and a port of 1 to 65535
// written without a leading zero.
func (r AppRedirect) Validate() error {
	if r == AppSchemeRedirect {
		return nil
	}

	for _, host := range []string{"http://127.0.0.1:", "http://[::1]:"} {
		portText, ok := strings.CutPrefix(string(r), host)
		if !ok {
			continue
		}

		portText, ok = strings.CutSuffix(portText, appCallbackPath)
		if n, err := strconv.Atoi(portText); ok && err == nil && n >= 1 && n <= 65535 && strconv.Itoa(n) == portText {
			return nil
		}
	}

	return &InvalidError{Field: "redirect_uri", Reason: "must be " + string(AppSchemeRedirect) +
		" or http://127.0.0.1:<port>" + appCallbackPath + " or http://[::1]:<port>" + appCallbackPath}
}

// Loopback reports whether r is the loopback form, the redirect of a desktop
// build that listens on the person's own machine.
func (r AppRedirect) Loopback() bool {
	return r != AppSchemeRedirect
}

// CodeChallenge is a PKCE S256 code challenge (RFC 7636 section 4.2): the
// unpadded base64url SHA-256 of the app's code verifier. The plain method is
// not accepted, so a code a browser leaks is useless without the verifier
// the app kept.
type CodeChallenge string

// Validate accepts the 43 characters that encode exactly 32 bytes.
func (c CodeChallenge) Validate() error {
	sum, err := base64.RawURLEncoding.Strict().DecodeString(string(c))
	if err != nil || len(sum) != sha256.Size {
		return &InvalidError{Field: "code_challenge", Reason: "must be the unpadded base64url SHA-256 of the code verifier (S256)"}
	}

	return nil
}

// CodeVerifier is the PKCE secret the app keeps until it exchanges the code.
type CodeVerifier string

const (
	minVerifierLen = 43
	maxVerifierLen = 128
)

// Validate accepts 43 to 128 characters of A-Z, a-z, 0-9, "-", ".", "_"
// and "~" (RFC 7636 section 4.1).
func (v CodeVerifier) Validate() error {
	unreserved := func(r rune) bool {
		return (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') && (r < '0' || r > '9') && !strings.ContainsRune("-._~", r)
	}

	if len(v) < minVerifierLen || len(v) > maxVerifierLen || strings.ContainsFunc(string(v), unreserved) {
		return &InvalidError{Field: "code_verifier", Reason: fmt.Sprintf("must be %d to %d unreserved characters", minVerifierLen, maxVerifierLen)}
	}

	return nil
}

// Challenge returns the S256 challenge of v.
func (v CodeVerifier) Challenge() CodeChallenge {
	sum := sha256.Sum256([]byte(v))

	return CodeChallenge(base64.RawURLEncoding.EncodeToString(sum[:]))
}

// AppAuthorization is what a signed-in person approves on the web app's
// sign-in page that the system browser opened: a sign-in of the dalbang app
// that will be sent back to Redirect and proves itself with the verifier of
// Challenge.
type AppAuthorization struct {
	Redirect  AppRedirect
	Challenge CodeChallenge
}

// Validate reports every invalid field; Classify shows the first.
func (a AppAuthorization) Validate() error {
	return errors.Join(a.Redirect.Validate(), a.Challenge.Validate())
}

// AppCodeExchange is the app's half of the sign-in: the code the redirect
// carried, the verifier it kept, and the redirect it asked for.
type AppCodeExchange struct {
	Code     string
	Verifier CodeVerifier
	Redirect AppRedirect
}

const maxAppCodeLen = 64

// Validate reports every invalid field; Classify shows the first.
func (e AppCodeExchange) Validate() error {
	return errors.Join(e.CheckCode(), e.Verifier.Validate(), e.Redirect.Validate())
}

// CheckCode reports a code that cannot be one the server made, which no
// exchange can take, whatever the other fields hold.
func (e AppCodeExchange) CheckCode() error {
	if e.Code == "" || len(e.Code) > maxAppCodeLen {
		return &InvalidError{Field: "code", Reason: "must be the code the redirect carried"}
	}

	return nil
}

// AppCodeLifetime is how long a sign-in code waits for its exchange. The app
// exchanges it the moment the redirect reaches it; the margin covers a phone
// that asks the person which app opens the link.
const AppCodeLifetime = 5 * time.Minute

// AppCodeRecord is a sign-in code as storage keeps it: the hash of the code,
// the account it signs in, and what the exchange must match.
type AppCodeRecord struct {
	Hash      TokenHash
	Account   AccountID
	Redirect  AppRedirect
	Challenge CodeChallenge
	ExpiresAt time.Time
}

// MaxAppCodes caps the codes one account has waiting for their exchange,
// which bounds what a signed-in client can make the server store.
const MaxAppCodes = 10

// AppCodeStore keeps the sign-in codes waiting for their exchange. Each
// names a stored account, and CreateAppCode refuses a code of a missing
// account, or one whose redirect or challenge fails Validate, with a storage
// failure.
type AppCodeStore interface {
	// CreateAppCode stores rec. It fails with ErrConflict when rec.Hash is
	// taken.
	CreateAppCode(ctx context.Context, rec AppCodeRecord) error

	// TakeAppCode returns the code whose hash is h and deletes it, expired
	// or not, so one code is exchanged at most once, and a wrong verifier
	// burns the code it guessed at.
	TakeAppCode(ctx context.Context, h TokenHash) (AppCodeRecord, error)

	// DeleteLapsedAppCodes deletes every code whose ExpiresAt is not after
	// now: one that lapsed is never exchanged.
	DeleteLapsedAppCodes(ctx context.Context, now time.Time) error

	// CountAppCodes returns how many codes of account are stored.
	CountAppCodes(ctx context.Context, account AccountID) (int, error)
}

// AppSignIn signs the native apps in through the system browser: the person
// signs in to the web app there, approves the app's sign-in, and the app
// exchanges the code the redirect brings it for a session of its own.
type AppSignIn interface {
	// AuthorizeApp approves, for the account p is signed in to, the sign-in
	// that req describes, and returns its one-time code: 128 random bits or
	// more, which storage keeps only as its hash. The code lapses after
	// AppCodeLifetime. An account with MaxAppCodes codes that have not
	// lapsed fails with ErrRateLimited.
	AuthorizeApp(ctx context.Context, p Principal, req AppAuthorization) (string, error)

	// ExchangeAppCode takes the code ex names and, when ex's verifier
	// matches its challenge and ex's redirect its redirect, starts a new
	// session of the code's account and logs session.started. Whatever the
	// outcome, the code is spent, also by a verifier or redirect that fails
	// Validate, which fails with an *InvalidError. An unknown or spent code,
	// a verifier that does not match and a redirect that does not match fail
	// with ErrUnauthenticated, alike; a lapsed code with ErrExpired.
	ExchangeAppCode(ctx context.Context, ex AppCodeExchange) (Session, error)
}
