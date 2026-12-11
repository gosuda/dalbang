package port

import (
	"context"
	"errors"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// SSOProvider is the OpenID Connect provider a team's members sign in with.
// The instance admin sets it, since an account it creates joins the server:
// a team's own owner could otherwise open sign-up to a provider it runs.
type SSOProvider struct {
	Team     TeamID
	Issuer   string
	ClientID string
	// ClientSecret is sealed to the server's own vault identity, since a
	// sign-in has no account whose key could open it.
	ClientSecret Sealed
	// EmailDomain is the one domain whose verified addresses may sign in,
	// such as example.com; it names at most one provider on the server.
	EmailDomain string
	UpdatedAt   time.Time
}

// SSOProviderInput is what the instance admin sets of a team's provider.
type SSOProviderInput struct {
	Issuer   string
	ClientID string
	// ClientSecret is the client's secret; empty on a change keeps the one
	// stored.
	ClientSecret string
	EmailDomain  string
}

// Validate reports every invalid field; Classify shows the first. The
// issuer is an https URL without query or fragment, as OpenID Connect
// Discovery requires.
func (in SSOProviderInput) Validate() error {
	var issuer error
	u, err := url.Parse(in.Issuer)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		issuer = &InvalidError{Field: "issuer", Reason: "must be an https URL without query, fragment or user, such as https://accounts.example.com"}
	}

	var domain error
	if !validHostName(in.EmailDomain) || strings.ToLower(in.EmailDomain) != in.EmailDomain {
		domain = &InvalidError{Field: "email_domain", Reason: "must be a lowercase domain such as example.com"}
	}

	return errors.Join(issuer, required("client_id", in.ClientID), domain)
}

// SSOIdentity links an account to its subject at an issuer. Sign-in finds
// an account by its identity alone, never by email, so a provider cannot
// claim an account it did not create or that was not linked to it.
type SSOIdentity struct {
	Issuer    string
	Subject   string
	Account   AccountID
	CreatedAt time.Time
}

// SSOReturn is where a finished sign-in sends the browser with its grant
// code: the web client, or the native app's link.
type SSOReturn string

const (
	SSOReturnWeb SSOReturn = "web"
	SSOReturnApp SSOReturn = "app"
)

// Validate accepts the two returns.
func (r SSOReturn) Validate() error {
	if r != SSOReturnWeb && r != SSOReturnApp {
		return &InvalidError{Field: "return_to", Reason: "must be web or app"}
	}

	return nil
}

// SSOFlow is a sign-in under way, between StartSSO and the provider's
// redirect back. Storage keeps the state parameter only as its hash.
type SSOFlow struct {
	StateHash TokenHash
	Team      TeamID
	// Nonce binds the ID token to this flow.
	Nonce string
	// Verifier is the PKCE verifier the server sends the provider, sealed to
	// the server's vault identity.
	Verifier Sealed
	// ClientChallenge is the S256 challenge of the client that started the
	// flow: only the holder of its verifier can exchange the grant.
	ClientChallenge string
	// Link is the account a signed-in person links to the identity, and
	// empty for a sign-in.
	Link      AccountID
	ReturnTo  SSOReturn
	ExpiresAt time.Time
}

// SSOGrant is a finished sign-in that waits for the client to exchange it
// for a session. Storage keeps its code only as its hash.
type SSOGrant struct {
	CodeHash        TokenHash
	Account         AccountID
	ClientChallenge string
	ExpiresAt       time.Time
}

// SSOStart is how a client starts a sign-in: the email names the provider
// by its domain, and the challenge binds the grant to the client.
type SSOStart struct {
	Email string
	// ClientChallenge is BASE64URL(SHA256(verifier)) of a verifier the
	// client keeps, as RFC 7636 S256 has it: 43 characters.
	ClientChallenge string
	ReturnTo        SSOReturn
	// Client is the address the request came from, which StartSSO counts
	// besides the email. The zero address is the one of a request whose
	// address no one could tell; StartSSOLink does not count it.
	Client netip.Addr
}

const s256ChallengeLen = 43

// Validate reports every invalid field; Classify shows the first.
func (s SSOStart) Validate() error {
	var challenge error
	if len(s.ClientChallenge) != s256ChallengeLen ||
		strings.ContainsFunc(s.ClientChallenge, func(r rune) bool { return !isASCIIAlnum(r) && r != '-' && r != '_' }) {
		challenge = &InvalidError{Field: "client_challenge", Reason: "must be the 43-character base64url S256 challenge of RFC 7636"}
	}

	return errors.Join(checkEmail(s.Email), challenge, s.ReturnTo.Validate())
}

// SSOProviderStore keeps the teams' providers. Each names a stored team,
// and a put naming a missing one fails with a storage failure.
type SSOProviderStore interface {
	// PutSSOProvider makes p the provider of p.Team, replacing any earlier
	// one. It fails with ErrConflict when another team's provider has
	// p.EmailDomain, and with a storage failure when p.ClientSecret fails
	// Sealed.Validate.
	PutSSOProvider(ctx context.Context, p SSOProvider) error

	SSOProvider(ctx context.Context, team TeamID) (SSOProvider, error)

	// SSOProviderByDomain returns the provider whose EmailDomain is domain.
	SSOProviderByDomain(ctx context.Context, domain string) (SSOProvider, error)

	// DeleteSSOProvider deletes team's provider. Identities stay, so a
	// provider set again later signs the same people in.
	DeleteSSOProvider(ctx context.Context, team TeamID) error
}

// SSOIdentityStore keeps the links between accounts and their subjects at
// issuers. Each names a stored account, and a create naming a missing one
// fails with a storage failure.
type SSOIdentityStore interface {
	// CreateSSOIdentity stores id. It fails with ErrConflict when its issuer
	// and subject are taken, or its account has an identity at its issuer.
	CreateSSOIdentity(ctx context.Context, id SSOIdentity) error

	SSOIdentity(ctx context.Context, issuer, subject string) (SSOIdentity, error)
}

// SSOFlowStore keeps the sign-ins under way and the grants that wait for
// their exchange. A flow names a stored team, and its link and a grant's
// account stored accounts; a create naming a missing one fails with a
// storage failure. Whether a flow or grant has lapsed is the app's to judge;
// storage hands each out once.
type SSOFlowStore interface {
	// CreateSSOFlow stores f. It fails with ErrConflict when its state hash
	// is taken, and with a storage failure when f.Verifier fails
	// Sealed.Validate.
	CreateSSOFlow(ctx context.Context, f SSOFlow) error

	// TakeSSOFlow returns the flow whose state hash is h and deletes it, so
	// one redirect back completes it.
	TakeSSOFlow(ctx context.Context, h TokenHash) (SSOFlow, error)

	// CreateSSOGrant stores g. It fails with ErrConflict when its code hash
	// is taken.
	CreateSSOGrant(ctx context.Context, g SSOGrant) error

	// TakeSSOGrant returns the grant whose code hash is h and deletes it, so
	// one exchange uses it.
	TakeSSOGrant(ctx context.Context, h TokenHash) (SSOGrant, error)

	// DropLapsedSignIns deletes the flows and grants whose ExpiresAt is not
	// after now, which no redirect or exchange can complete any more, and
	// returns how many it deleted.
	DropLapsedSignIns(ctx context.Context, now time.Time) (int, error)
}

// OIDCClaims are what a provider's verified ID token says of the person.
type OIDCClaims struct {
	Issuer        string
	Subject       string
	Email         string
	EmailVerified bool
}

// Validate checks what a provider wrote: a subject, and an email, when it
// sent one, that an account could hold.
func (c OIDCClaims) Validate() error {
	var email error
	if c.Email != "" {
		email = checkEmail(c.Email)
	}

	return errors.Join(required("subject", c.Subject), email)
}

// OIDCClient is one provider as the OpenID Connect adapter reaches it.
type OIDCClient struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	RedirectURI  string
}

// OIDCAuthorization is one authorization request of the code flow: the
// client that makes it, its state and nonce, and the PKCE verifier whose
// S256 challenge it sends.
type OIDCAuthorization struct {
	Client   OIDCClient
	State    string
	Nonce    string
	Verifier string
}

// OIDC speaks OpenID Connect to providers, implemented by internal/out/oidc
// over coreos/go-oidc. It discovers each issuer, reaches public addresses
// only, and decides nothing about accounts.
type OIDC interface {
	// AuthURL returns the provider's authorization URL for the code flow
	// with PKCE S256, the openid and email scopes, a's state and nonce.
	AuthURL(ctx context.Context, a OIDCAuthorization) (string, error)

	// Exchange redeems the code that a's request earned, with a's verifier,
	// and returns the claims of the ID token, whose signature, issuer,
	// audience, expiry and nonce it has verified. A token that fails any
	// check, and a code the provider refuses, fail with ErrUnauthenticated.
	Exchange(ctx context.Context, a OIDCAuthorization, code string) (OIDCClaims, error)
}

// SSOProviders is how the instance admin sets teams' providers.
type SSOProviders interface {
	// SetSSOProvider sets team's provider; only the instance admin may, and
	// any other role fails with ErrForbidden.
	SetSSOProvider(ctx context.Context, p Principal, team TeamID, in SSOProviderInput) (SSOProvider, error)

	// RemoveSSOProvider removes team's provider, for the instance admin.
	RemoveSSOProvider(ctx context.Context, p Principal, team TeamID) error
}

// SSOSignIn signs people in with their team's provider. A sign-in finds the
// account linked to the token's issuer and subject; when none is linked and
// the token's email is verified, in the provider's domain and names no
// account, it creates an instance member in the provider's team and links
// it. Any other sign-in fails with ErrUnauthenticated, so the answer does not
// tell which emails have accounts. An account a sign-in created
// (Account.SSOCreated) follows the provider: a later sign-in whose token
// verifies another email, in the provider's domain and of no account, moves
// the account's address there, keeps its confirmation and logs
// account.email_changed. Any other token leaves the address, and the sign-in
// goes on.
type SSOSignIn interface {
	// StartSSO starts a sign-in for the provider of start.Email's domain and
	// returns the provider's URL to open. A domain no provider has fails with
	// ErrNotFound.
	StartSSO(ctx context.Context, start SSOStart) (string, error)

	// StartSSOLink starts a flow that links p's account to its identity at
	// the provider of p's team; it needs no email. The link completes only
	// when the token's verified email is p's, ignoring ASCII letter case:
	// the redirect back carries no session, so the state alone names the
	// flow, and whoever finishes the provider's sign-in would otherwise
	// bind their subject to p's account.
	StartSSOLink(ctx context.Context, p Principal, start SSOStart) (string, error)

	// FinishSSO completes the flow of state with the provider's code and
	// returns where to send the browser: the flow's return, with a one-time
	// grant code that lapses after two minutes. An empty code is the
	// provider's refusal. A sign-in that fails returns its error and, beside
	// it, the same return with the error's code in place of the grant code:
	// the web client's for a state that names no flow. An unknown state, a
	// refusal and a token the sign-in rules do not admit fail with
	// ErrUnauthenticated, a lapsed state with ErrExpired, and a provider
	// that cannot be reached with ErrUnavailable. A server without single
	// sign-on returns no return beside its ErrUnavailable.
	FinishSSO(ctx context.Context, state, code string) (string, error)

	// ExchangeSSO trades a grant code and the verifier of its client's
	// challenge for a session. A wrong verifier uses the grant up and fails
	// with ErrUnauthenticated, as an unknown or lapsed code does.
	ExchangeSSO(ctx context.Context, code, verifier string) (Session, error)
}
