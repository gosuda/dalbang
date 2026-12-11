package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"gosuda.org/dalbang/internal/port"
)

const (
	// ssoFlowLifetime bounds the time between a sign-in's start and the
	// provider's redirect back.
	ssoFlowLifetime = 10 * time.Minute
	// ssoGrantLifetime bounds the time between the redirect back and the
	// client's exchange of the grant.
	ssoGrantLifetime = 2 * time.Minute
	// ssoAppReturn is the native app's link a sign-in ends at.
	ssoAppReturn = "dalbang://sso"
	// maxStartsPerClient is how many sign-ins one client may start in
	// failureWindow: more than the people behind one shared address start in
	// that time, and few enough that a spray from one address stores no more
	// flows than this.
	maxStartsPerClient = 60
)

// SSO is how the app reaches teams' OpenID Connect providers. The zero SSO
// reaches none, and every single sign-on use case fails with
// ErrUnavailable: a sign-in needs a public origin to come back to.
type SSO struct {
	OIDC port.OIDC
	// RedirectURI is the API's callback, which providers send the browser
	// back to.
	RedirectURI string
	// WebReturn is the web client's address, where a sign-in started there
	// ends.
	WebReturn string
}

var (
	_ port.SSOProviders = (*App)(nil)
	_ port.SSOSignIn    = (*App)(nil)
)

var errNoSSO = fmt.Errorf("this server has no single sign-on, which needs listen.public_origin: %w", port.ErrUnavailable)

// check refuses an SSO with some of its fields and not the others.
func (s SSO) check() error {
	if (s.OIDC == nil) != (s.RedirectURI == "") || (s.OIDC == nil) != (s.WebReturn == "") {
		return errors.New("single sign-on needs its client, redirect URI and web return together")
	}

	return nil
}

// SetSSOProvider seals the client secret to the server's identity, and
// starts no sign-in: it reads the issuer's Discovery, so a provider that
// cannot start one is refused when it is set.
func (a *App) SetSSOProvider(ctx context.Context, p port.Principal, team port.TeamID, in port.SSOProviderInput) (port.SSOProvider, error) {
	prov, err := a.setSSOProvider(ctx, p, team, in)
	if err != nil {
		return port.SSOProvider{}, fmt.Errorf("set the SSO provider of team %s: %w", team, err)
	}

	return prov, nil
}

func (a *App) setSSOProvider(ctx context.Context, p port.Principal, team port.TeamID, in port.SSOProviderInput) (port.SSOProvider, error) {
	if err := a.ssoReady(p); err != nil {
		return port.SSOProvider{}, err
	}

	if err := in.Validate(); err != nil {
		return port.SSOProvider{}, err
	}

	secret, err := a.providerSecret(ctx, team, in.ClientSecret)
	if err != nil {
		return port.SSOProvider{}, err
	}

	probe := port.OIDCAuthorization{
		Client: port.OIDCClient{Issuer: in.Issuer, ClientID: in.ClientID, ClientSecret: secret, RedirectURI: a.sso.RedirectURI},
		State:  rand.Text(), Nonce: rand.Text(), Verifier: rand.Text() + rand.Text(),
	}
	if _, err := a.sso.OIDC.AuthURL(ctx, probe); err != nil {
		return port.SSOProvider{}, fmt.Errorf("%w: %w", &port.InvalidError{Field: "issuer", Reason: "must serve OpenID Connect Discovery with https endpoints"}, err)
	}

	sealed, err := seal([]byte(secret), a.agent.keys.server.Recipient())
	if err != nil {
		return port.SSOProvider{}, err
	}

	prov := port.SSOProvider{Team: team, Issuer: in.Issuer, ClientID: in.ClientID, ClientSecret: sealed, EmailDomain: in.EmailDomain, UpdatedAt: time.Now()}

	err = a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if err := tx.PutSSOProvider(ctx, prov); err != nil {
			return err
		}

		changed := port.TeamSSOChanged{Issuer: prov.Issuer, ClientID: prov.ClientID, EmailDomain: prov.EmailDomain}

		return appendEvents(ctx, tx, accountStream(p.Account.ID), fact{port.TeamStream(team), changed})
	})

	return prov, err
}

// providerSecret returns the client secret team's provider is to have:
// given, the one given, and empty, the one stored. It fails with
// ErrNotFound for a team that is not stored.
func (a *App) providerSecret(ctx context.Context, team port.TeamID, given string) (string, error) {
	secret := given

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if _, err := tx.Team(ctx, team); err != nil {
			return err
		}

		stored, err := tx.SSOProvider(ctx, team)

		switch {
		case given != "":
			return nil
		case errors.Is(err, port.ErrNotFound):
			return &port.InvalidError{Field: "client_secret", Reason: "must be set when the team has no provider"}
		case err != nil:
			return err
		}

		plain, err := open(stored.ClientSecret, a.agent.keys.server)
		secret = string(plain)
		clear(plain)

		return err
	})

	return secret, err
}

// RemoveSSOProvider leaves the identities linked, so the same people sign
// in again once a provider is set again.
func (a *App) RemoveSSOProvider(ctx context.Context, p port.Principal, team port.TeamID) error {
	if err := p.InstanceAdmin(); err != nil {
		return fmt.Errorf("remove the SSO provider of team %s: %w", team, err)
	}

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if _, err := tx.Team(ctx, team); err != nil {
			return err
		}

		if err := tx.DeleteSSOProvider(ctx, team); err != nil {
			return err
		}

		return appendEvents(ctx, tx, accountStream(p.Account.ID), fact{port.TeamStream(team), port.TeamSSOChanged{}})
	})
	if err != nil {
		return fmt.Errorf("remove the SSO provider of team %s: %w", team, err)
	}

	return nil
}

// ssoReady refuses p unless it is the instance admin, and the server
// unless it reaches providers and holds the vault identity that seals
// their secrets.
func (a *App) ssoReady(p port.Principal) error {
	switch err := p.InstanceAdmin(); {
	case err != nil:
		return err
	case a.sso.OIDC == nil:
		return errNoSSO
	case a.agent.keys.server == nil:
		return errNoVault
	default:
		return nil
	}
}

// StartSSO counts every start against start.Client and start.Email, since
// each stores a flow and reaches the provider without a session. The client
// is counted first, so a client already refused spends none of an email's
// starts.
func (a *App) StartSSO(ctx context.Context, start port.SSOStart) (string, error) {
	if err := start.Validate(); err != nil {
		return "", fmt.Errorf("start a sign-in: %w", err)
	}

	if _, ok := a.ssoAddrs.admit(clientKey(start.Client)); !ok {
		return "", fmt.Errorf("start a sign-in: %w", port.ErrRateLimited)
	}

	if _, ok := a.ssoStarts.admit(asciiLower(start.Email)); !ok {
		return "", fmt.Errorf("start a sign-in: %w", port.ErrRateLimited)
	}

	var prov port.SSOProvider

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		prov, err = tx.SSOProviderByDomain(ctx, emailDomain(start.Email))

		return err
	})
	if err != nil {
		return "", fmt.Errorf("start a sign-in: %w", err)
	}

	return a.beginFlow(ctx, prov, start, "")
}

// clientKey is what the limit counts a client as: its IPv4 address, or its
// IPv6 /64, the least a network gives one subscriber, so a spray over the
// addresses of one network fills one count; and one key for a request whose
// address no one could tell.
func clientKey(a netip.Addr) string {
	a = a.Unmap()

	switch {
	case !a.IsValid():
		return ""
	case a.Is6():
		prefix, _ := a.Prefix(64)

		return prefix.String()
	default:
		return a.String()
	}
}

// StartSSOLink names p's own email in the flow's start, so the flow is
// checked as a sign-in's is.
func (a *App) StartSSOLink(ctx context.Context, p port.Principal, start port.SSOStart) (string, error) {
	start.Email = p.Account.Email
	if err := start.Validate(); err != nil {
		return "", fmt.Errorf("start a link: %w", err)
	}

	var prov port.SSOProvider

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		m, err := tx.Membership(ctx, p.Account.ID)

		switch {
		case errors.Is(err, port.ErrNotFound):
			return port.ErrNoTeam
		case err != nil:
			return err
		}

		prov, err = tx.SSOProvider(ctx, m.Team)

		return err
	})
	if err != nil {
		return "", fmt.Errorf("start a link: %w", err)
	}

	return a.beginFlow(ctx, prov, start, p.Account.ID)
}

// beginFlow stores a flow at prov, its state only as a hash and its
// verifier sealed, and returns the provider's URL for it.
func (a *App) beginFlow(ctx context.Context, prov port.SSOProvider, start port.SSOStart, link port.AccountID) (string, error) {
	if a.sso.OIDC == nil {
		return "", errNoSSO
	}

	if a.agent.keys.server == nil {
		return "", errNoVault
	}

	client, err := a.ssoClient(prov)
	if err != nil {
		return "", err
	}

	state, stateHash := newToken()
	req := port.OIDCAuthorization{Client: client, State: state, Nonce: rand.Text(), Verifier: rand.Text() + rand.Text()}

	authURL, err := a.sso.OIDC.AuthURL(ctx, req)
	if err != nil {
		return "", fmt.Errorf("reach the provider %s: %w: %w", prov.Issuer, port.ErrUnavailable, err)
	}

	sealed, err := seal([]byte(req.Verifier), a.agent.keys.server.Recipient())
	if err != nil {
		return "", err
	}

	flow := port.SSOFlow{
		StateHash: stateHash, Team: prov.Team, Nonce: req.Nonce, Verifier: sealed, ClientChallenge: start.ClientChallenge,
		Link: link, ReturnTo: start.ReturnTo, ExpiresAt: time.Now().Add(ssoFlowLifetime),
	}

	err = a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateSSOFlow(ctx, flow)
	})
	if err != nil {
		return "", err
	}

	return authURL, nil
}

// ssoClient is prov as the OIDC adapter reaches it, its secret opened.
func (a *App) ssoClient(prov port.SSOProvider) (port.OIDCClient, error) {
	secret, err := open(prov.ClientSecret, a.agent.keys.server)
	if err != nil {
		return port.OIDCClient{}, fmt.Errorf("open the client secret of %s: %w", prov.Issuer, err)
	}
	defer clear(secret)

	return port.OIDCClient{Issuer: prov.Issuer, ClientID: prov.ClientID, ClientSecret: string(secret), RedirectURI: a.sso.RedirectURI}, nil
}

// takenFlow is a flow taken from storage, with its verifier opened and the
// provider of its team.
type takenFlow struct {
	flow     port.SSOFlow
	prov     port.SSOProvider
	verifier string
}

// FinishSSO takes the flow in a transaction of its own, so a redirect uses
// it up whatever comes after.
func (a *App) FinishSSO(ctx context.Context, state, code string) (string, error) {
	taken, err := a.takeFlow(ctx, state)
	if err != nil {
		return a.ssoReturn(taken.flow, "", err), fmt.Errorf("finish a sign-in: %w", err)
	}

	grant, err := a.finish(ctx, taken, code)
	if err != nil {
		return a.ssoReturn(taken.flow, "", err), fmt.Errorf("finish a sign-in at %s: %w", taken.prov.Issuer, err)
	}

	return a.ssoReturn(taken.flow, grant, nil), nil
}

// ssoReturn is where a finished sign-in sends the browser: the return of
// flow, with the grant code or, when err is set, its code as sso_error, and
// the challenge of the client that started flow as sso_challenge. Every
// tab of the web client sees a return, and only that challenge tells which
// one started it. A flow storage did not have, zero here, returns to the
// web client and names no challenge. A server without single sign-on has
// no return, and answers with none.
func (a *App) ssoReturn(flow port.SSOFlow, grant string, err error) string {
	if a.sso.WebReturn == "" {
		return ""
	}

	key, value := "code", grant
	if err != nil {
		code, _ := port.Classify(err)
		key, value = "sso_error", string(code)
	}

	base := a.sso.WebReturn
	switch {
	case flow.ReturnTo == port.SSOReturnApp:
		base = ssoAppReturn
	case err == nil:
		key = "sso_code"
	}

	fragment := key + "=" + value
	if flow.ClientChallenge != "" {
		fragment += "&sso_challenge=" + flow.ClientChallenge
	}

	return base + "#" + fragment
}

// takeFlow takes state's flow and commits the take before it judges the
// flow, so a refused or lapsed flow is used up too.
func (a *App) takeFlow(ctx context.Context, state string) (takenFlow, error) {
	if a.sso.OIDC == nil {
		return takenFlow{}, errNoSSO
	}

	if a.agent.keys.server == nil {
		return takenFlow{}, errNoVault
	}

	var (
		taken   takenFlow
		refusal error
	)

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		taken.flow, err = tx.TakeSSOFlow(ctx, hashToken(state))
		if err != nil {
			return unauthenticatedIfMissing(err)
		}

		if !time.Now().Before(taken.flow.ExpiresAt) {
			refusal = fmt.Errorf("the sign-in lapsed: %w", port.ErrExpired)

			return nil
		}

		taken.prov, err = tx.SSOProvider(ctx, taken.flow.Team)
		if errors.Is(err, port.ErrNotFound) {
			refusal = fmt.Errorf("the team's provider was removed: %w", port.ErrUnauthenticated)

			return nil
		}

		return err
	})
	if err == nil {
		err = refusal
	}

	if err != nil {
		return takenFlow{flow: taken.flow}, err
	}

	verifier, err := open(taken.flow.Verifier, a.agent.keys.server)
	if err != nil {
		return takenFlow{flow: taken.flow}, err
	}
	defer clear(verifier)

	taken.verifier = string(verifier)

	return taken, nil
}

// finish redeems code at the flow's provider and issues a grant to the
// account its claims admit.
func (a *App) finish(ctx context.Context, taken takenFlow, code string) (string, error) {
	if code == "" {
		return "", fmt.Errorf("the provider refused the sign-in: %w", port.ErrUnauthenticated)
	}

	client, err := a.ssoClient(taken.prov)
	if err != nil {
		return "", err
	}

	claims, err := a.sso.OIDC.Exchange(ctx, port.OIDCAuthorization{Client: client, Nonce: taken.flow.Nonce, Verifier: taken.verifier}, code)

	switch {
	case errors.Is(err, port.ErrUnauthenticated):
		return "", err
	case err != nil:
		return "", fmt.Errorf("%w: %w", port.ErrUnavailable, err)
	case claims.Issuer != taken.prov.Issuer:
		return "", fmt.Errorf("the token's issuer is %s: %w", claims.Issuer, port.ErrUnauthenticated)
	}

	if err := claims.Validate(); err != nil {
		return "", fmt.Errorf("the token's claims: %w: %w", port.ErrUnauthenticated, err)
	}

	if taken.flow.Link != "" {
		return a.link(ctx, taken, claims)
	}

	return a.signInAs(ctx, taken, claims)
}

// link binds claims' identity to the flow's account when the token's
// verified email is that account's own.
func (a *App) link(ctx context.Context, taken takenFlow, claims port.OIDCClaims) (string, error) {
	var code string

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		account, err := tx.Account(ctx, taken.flow.Link)
		if err != nil {
			return err
		}

		if !claims.EmailVerified || asciiLower(claims.Email) != asciiLower(account.Email) {
			return fmt.Errorf("the provider's verified email is not the linking account's: %w", port.ErrUnauthenticated)
		}

		id, err := tx.SSOIdentity(ctx, claims.Issuer, claims.Subject)

		switch {
		case err == nil && id.Account != account.ID:
			return fmt.Errorf("the identity links another account: %w", port.ErrUnauthenticated)
		case errors.Is(err, port.ErrNotFound):
			err = tx.CreateSSOIdentity(ctx, port.SSOIdentity{Issuer: claims.Issuer, Subject: claims.Subject, Account: account.ID, CreatedAt: time.Now()})
			if errors.Is(err, port.ErrConflict) {
				return fmt.Errorf("the account links another identity at %s: %w", claims.Issuer, port.ErrUnauthenticated)
			}
		}

		if err != nil {
			return err
		}

		code, err = issueGrant(ctx, tx, account.ID, taken.flow.ClientChallenge)

		return err
	})

	return code, err
}

// errNoIdentity marks a sign-in whose identity is linked to no account.
var errNoIdentity = errors.New("the identity is linked to no account")

// signInAs issues a grant to the account claims' identity is linked to.
// When none is, it hashes an unusable password first, outside any
// transaction, and then decides in one whether the claims may create an
// account: every refusal hashes as a creation does, so the time taken does
// not tell which emails have accounts.
func (a *App) signInAs(ctx context.Context, taken takenFlow, claims port.OIDCClaims) (string, error) {
	var code string

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		code, err = taken.grantToLinked(ctx, tx, claims)

		return err
	})
	if !errors.Is(err, errNoIdentity) {
		return code, err
	}

	password, err := a.passwords.hash(ctx, rand.Text()+rand.Text())
	if err != nil {
		return "", err
	}

	err = a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		code, err = taken.grantToLinked(ctx, tx, claims)
		if !errors.Is(err, errNoIdentity) {
			return err
		}

		account, err := newcomer{team: taken.flow.Team, claims: claims, password: password}.create(ctx, tx)
		if err != nil {
			return err
		}

		code, err = issueGrant(ctx, tx, account, taken.flow.ClientChallenge)

		return err
	})

	return code, err
}

// grantToLinked issues a grant to the account claims' identity names, after
// followProvider, and fails with errNoIdentity when it names none.
func (t takenFlow) grantToLinked(ctx context.Context, tx port.RepoTx, claims port.OIDCClaims) (string, error) {
	id, err := tx.SSOIdentity(ctx, claims.Issuer, claims.Subject)

	switch {
	case errors.Is(err, port.ErrNotFound):
		return "", errNoIdentity
	case err != nil:
		return "", err
	}

	if err := t.followProvider(ctx, tx, claims, id.Account); err != nil {
		return "", err
	}

	return issueGrant(ctx, tx, id.Account, t.flow.ClientChallenge)
}

// followProvider moves the account id, when single sign-on created it, to
// the email claims say, so that its address is the provider's and never
// another account's: the provider must vouch for the email, and no account
// may hold it, this one included in another letter case. Any other claims
// leave the address, and the sign-in goes on. The new address keeps the
// confirmation, since the provider verified it.
func (t takenFlow) followProvider(ctx context.Context, tx port.RepoTx, claims port.OIDCClaims, id port.AccountID) error {
	account, err := tx.Account(ctx, id)
	if err != nil || !account.SSOCreated || !vouches(t.prov, claims) {
		return err
	}

	switch _, _, err := tx.AccountByEmail(ctx, claims.Email); {
	case err == nil:
		// A sign-in does not fail for what the provider cannot give.
		return nil
	case !errors.Is(err, port.ErrNotFound):
		return err
	}

	if _, err := changeAddress(ctx, tx, account, claims.Email); err != nil {
		return err
	}

	if account.EmailConfirmed {
		return tx.ConfirmAccountEmail(ctx, id)
	}

	return nil
}

// vouches is whether prov vouches for the email of claims: the token is its
// own, and says the email is verified and in the domain it serves.
func vouches(prov port.SSOProvider, claims port.OIDCClaims) bool {
	return claims.EmailVerified && claims.Issuer == prov.Issuer && emailDomain(claims.Email) == prov.EmailDomain
}

// newcomer is a person whose identity is linked to no account, signing in
// with the provider of team, and the unusable password hash its account
// would store.
type newcomer struct {
	team     port.TeamID
	claims   port.OIDCClaims
	password port.PasswordHash
}

// admitted fails with ErrUnauthenticated unless n's token says an email
// that is verified, in the domain of team's provider as it stands, and of
// no account.
func (n newcomer) admitted(ctx context.Context, tx port.RepoTx) error {
	refused := fmt.Errorf("the token's email may not create an account: %w", port.ErrUnauthenticated)

	prov, err := tx.SSOProvider(ctx, n.team)

	switch {
	case errors.Is(err, port.ErrNotFound):
		return refused
	case err != nil:
		return err
	case !vouches(prov, n.claims):
		return refused
	}

	_, _, err = tx.AccountByEmail(ctx, n.claims.Email)

	switch {
	case err == nil:
		return refused
	case errors.Is(err, port.ErrNotFound):
		return nil
	default:
		return err
	}
}

// create creates a member account of n's team for n and links it to n's
// identity, once admitted allows it.
func (n newcomer) create(ctx context.Context, tx port.RepoTx) (port.AccountID, error) {
	if err := n.admitted(ctx, tx); err != nil {
		return "", err
	}

	localPart, _, _ := strings.Cut(n.claims.Email, "@")
	account := newAccount(n.claims.Email, localPart, port.RoleMember, false)
	account.SSOCreated = true

	if err := tx.CreateAccount(ctx, account, n.password); err != nil {
		return "", err
	}

	if err := tx.AddMember(ctx, port.Membership{Team: n.team, Account: account.ID, Role: port.TeamMember, Since: account.CreatedAt}); err != nil {
		return "", err
	}

	id := port.SSOIdentity{Issuer: n.claims.Issuer, Subject: n.claims.Subject, Account: account.ID, CreatedAt: account.CreatedAt}
	if err := tx.CreateSSOIdentity(ctx, id); err != nil {
		return "", err
	}

	created := fact{accountStream(account.ID), port.AccountCreated{AccountID: account.ID, Email: account.Email, Name: account.Name, Role: account.Role}}
	added := fact{port.TeamStream(n.team), port.TeamMemberAdded{Account: account.ID, Role: port.TeamMember}}

	return account.ID, appendEvents(ctx, tx, accountStream(account.ID), created, added)
}

// issueGrant stores a grant for account bound to challenge and returns its
// code, the only copy.
func issueGrant(ctx context.Context, tx port.RepoTx, account port.AccountID, challenge string) (string, error) {
	code, h := newToken()
	g := port.SSOGrant{CodeHash: h, Account: account, ClientChallenge: challenge, ExpiresAt: time.Now().Add(ssoGrantLifetime)}

	return code, tx.CreateSSOGrant(ctx, g)
}

// ExchangeSSO takes the grant and commits the take even when it refuses
// it, so a wrong verifier uses the grant up.
func (a *App) ExchangeSSO(ctx context.Context, code, verifier string) (port.Session, error) {
	var (
		sess    port.Session
		refused bool
	)

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		g, err := tx.TakeSSOGrant(ctx, hashToken(code))
		if err != nil {
			return unauthenticatedIfMissing(err)
		}

		now := time.Now()
		if !now.Before(g.ExpiresAt) || !s256Matches(verifier, g.ClientChallenge) {
			refused = true

			return nil
		}

		sess, err = startSession(ctx, tx, g.Account, now)

		return err
	})

	switch {
	case err != nil:
		return port.Session{}, fmt.Errorf("exchange a sign-in: %w", err)
	case refused:
		return port.Session{}, fmt.Errorf("exchange a sign-in: a lapsed grant or a wrong verifier: %w", port.ErrUnauthenticated)
	default:
		return sess, nil
	}
}

// s256Matches reports, in constant time, whether challenge is the RFC 7636
// S256 challenge of verifier.
func s256Matches(verifier, challenge string) bool {
	sum := sha256.Sum256([]byte(verifier))

	return subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(challenge)) == 1
}

// emailDomain is the part of email after its last @, with ASCII letters
// folded, as providers' domains are stored.
func emailDomain(email string) string {
	return asciiLower(email[strings.LastIndexByte(email, '@')+1:])
}
