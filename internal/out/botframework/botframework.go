// Package botframework talks to Bot Framework for a Teams channel: it
// verifies the activities Bot Framework posts to the server, and sends
// replies through the Bot Connector service. It hides the protocol: Bot
// Framework's OpenID metadata and signing keys, the JWT checks its
// authentication document lists, Microsoft Entra's client-credentials
// grant, and the activity format.
package botframework

import (
	"cmp"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

const (
	// metadataURL and issuer are Bot Framework's, for tokens from the
	// channels to a bot.
	metadataURL = "https://login.botframework.com/v1/.well-known/openidconfiguration"
	issuer      = "https://api.botframework.com"
	// clockSkew is the industry-standard skew the authentication document
	// allows on a token's lifetime.
	clockSkew = 5 * time.Minute
	// keysMaxAge: the document asks for a fresh key set at least once a day.
	keysMaxAge = 24 * time.Hour
	// refetchAfter bounds how often the key set is fetched again for a key
	// it lacks, or after a fetch failed, so posts without a session cannot
	// drive the server's fetches.
	refetchAfter     = 5 * time.Minute
	maxMetadataBytes = 64 << 10
	// maxKeysBytes caps the key set, 786 KB when it was recorded.
	maxKeysBytes = 4 << 20
	callTimeout  = 30 * time.Second
	// minKeyBits refuses a signing key too short to trust.
	minKeyBits = 2048
)

// Client is port.BotFramework. Its key set is cached for every channel.
type Client struct {
	transport http.RoundTripper

	// fetching lets one fetch of the key set run at a time. It is held
	// across the network, which mu never is, so a slow fetch holds up no
	// token whose key is cached.
	fetching sync.Mutex

	mu sync.Mutex
	// +checklocks:mu
	keys map[string]signingKey
	// +checklocks:mu
	fetchedAt time.Time
	// +checklocks:mu
	triedAt time.Time
}

var _ port.BotFramework = (*Client)(nil)

// signingKey is one key of Bot Framework's set, with the channels it may
// sign for. An empty list endorses none.
type signingKey struct {
	public       *rsa.PublicKey
	endorsements []string
}

// New returns a Client that reaches Bot Framework, Entra and the Bot
// Connector service through transport. It follows no redirect, so a secret
// or token goes to no host but the one it was sent to.
func New(transport http.RoundTripper) *Client {
	return &Client{transport: transport}
}

func unauthenticated(reason string) error {
	return fmt.Errorf("bot framework token: %s: %w", reason, port.ErrUnauthenticated)
}

var errNotActivity = &port.InvalidError{Field: "body", Reason: "must be a Bot Framework activity"}

// claims are the claims of a Bot Framework token that are checked.
type claims struct {
	Issuer     string          `json:"iss"`
	Audience   json.RawMessage `json:"aud"`
	Expires    *float64        `json:"exp"`
	NotBefore  *float64        `json:"nbf"`
	ServiceURL string          `json:"serviceurl"`
}

// activity is the part of an activity the channel reads.
type activity struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	ServiceURL string `json:"serviceUrl"`
	ChannelID  string `json:"channelId"`
	Text       string `json:"text"`
	From       struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"from"`
	Conversation struct {
		ID string `json:"id"`
	} `json:"conversation"`
}

// ReadActivity implements port.BotFramework. The token is verified before
// the body is read, so a request without a good token learns nothing of
// how its body would be taken.
func (c *Client) ReadActivity(ctx context.Context, appID, authorization string, body []byte) (port.ChannelInbound, bool, error) {
	tc, key, err := c.verify(ctx, appID, authorization)
	if err != nil {
		return port.ChannelInbound{}, false, err
	}

	var a activity
	if json.Unmarshal(body, &a) != nil || a.Type == "" || a.ServiceURL == "" {
		return port.ChannelInbound{}, false, errNotActivity
	}

	if err := a.authorizedBy(tc, key); err != nil {
		return port.ChannelInbound{}, false, err
	}

	if a.Type != "message" {
		return port.ChannelInbound{}, false, nil
	}

	in, err := a.inbound()

	return in, err == nil, err
}

// authorizedBy reports whether a token with claims tc, signed by key, may
// carry a: the token names a's serviceUrl, and key endorses a's channel.
func (a activity) authorizedBy(tc claims, key signingKey) error {
	switch {
	case tc.ServiceURL != a.ServiceURL:
		return unauthenticated("its serviceurl claim is not the activity's serviceUrl")
	case !slices.Contains(key.endorsements, a.ChannelID):
		return unauthenticated("its key does not endorse the activity's channel")
	default:
		return nil
	}
}

// inbound returns the message a carries, which a reply answers in its
// conversation, at its serviceUrl.
func (a activity) inbound() (port.ChannelInbound, error) {
	in := port.ChannelInbound{
		ExternalID: a.ID,
		From:       port.ChannelSender(cmp.Or(a.From.Name, a.From.ID)),
		Text:       port.ChannelText(a.Text),
		ReplyTo:    port.ChannelAddress{Conversation: a.Conversation.ID, Thread: a.ID, ServiceURL: a.ServiceURL},
		ReceivedAt: time.Now(),
	}

	if a.From.ID == "" || (port.ChannelMessage{ChannelInbound: in}).Check(port.ChannelTeams) != nil {
		return port.ChannelInbound{}, &port.InvalidError{Field: "body", Reason: "must be a message activity with an ID, a sender, a conversation and an https serviceUrl"}
	}

	return in, nil
}

// verify checks authorization as the authentication document lists:
// a Bearer JWT signed with RS256 by a key of Bot Framework's set, issued
// by Bot Framework for appID, and within its lifetime. It returns the
// claims and the key.
func (c *Client) verify(ctx context.Context, appID, authorization string) (claims, signingKey, error) {
	parts, kid, err := split(authorization)
	if err != nil {
		return claims{}, signingKey{}, err
	}

	key, err := c.key(ctx, kid)
	if err != nil {
		return claims{}, signingKey{}, err
	}

	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))

	if err != nil || rsa.VerifyPKCS1v15(key.public, crypto.SHA256, digest[:], sig) != nil {
		return claims{}, signingKey{}, unauthenticated("its signature does not verify")
	}

	var tc claims
	if decodePart(parts[1], &tc) != nil {
		return claims{}, signingKey{}, unauthenticated("its claims are not JSON")
	}

	return tc, key, tc.check(appID, time.Now())
}

// split returns the three parts of authorization's Bearer JWT and the ID
// of the key its header names. Only RS256 is taken: the alg of a token is
// the sender's, and none or HS256 would let the sender sign it.
func split(authorization string) ([]string, string, error) {
	raw, ok := strings.CutPrefix(authorization, "Bearer ")
	parts := strings.Split(raw, ".")

	if !ok || len(parts) != 3 {
		return nil, "", unauthenticated("not a Bearer JWT")
	}

	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if decodePart(parts[0], &header) != nil || header.Alg != "RS256" || header.Kid == "" {
		return nil, "", unauthenticated("not signed with RS256 by a named key")
	}

	return parts, header.Kid, nil
}

// check reports whether tc names Bot Framework as issuer, appID as
// audience and a serviceurl, and holds at now give or take clockSkew.
func (tc claims) check(appID string, now time.Time) error {
	switch {
	case tc.Issuer != issuer:
		return unauthenticated("its issuer is not Bot Framework")
	case appID == "" || !slices.Contains(audiences(tc.Audience), appID):
		return unauthenticated("its audience is not the channel's app")
	case tc.ServiceURL == "":
		return unauthenticated("it names no serviceurl")
	case tc.Expires == nil || now.After(unixTime(*tc.Expires).Add(clockSkew)):
		return unauthenticated("it has expired")
	case tc.NotBefore != nil && now.Before(unixTime(*tc.NotBefore).Add(-clockSkew)):
		return unauthenticated("it is not valid yet")
	default:
		return nil
	}
}

// audiences reads an aud claim, which RFC 7519 lets be one string or a
// list of them.
func audiences(raw json.RawMessage) []string {
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		return list
	}

	var one string
	if json.Unmarshal(raw, &one) == nil {
		return []string{one}
	}

	return nil
}

func unixTime(seconds float64) time.Time {
	return time.Unix(int64(seconds), 0)
}

func decodePart(part string, v any) error {
	data, err := base64.RawURLEncoding.DecodeString(part)
	if err != nil {
		return fmt.Errorf("decode a token part: %w", err)
	}

	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("decode a token part: %w", err)
	}

	return nil
}

// key returns the key kid of Bot Framework's set. The set is fetched when
// the cached one is older than keysMaxAge or lacks kid, at most once in
// refetchAfter, whether the fetch works or fails. A refresh that fails
// keeps the set the client had, so an outage of Bot Framework's metadata
// does not refuse activities signed by a key it already knew, and a kid
// that set lacks is unauthenticated as it would be after a fetch that
// worked. The fetch runs to its end though ctx ends: it is the one fetch
// in refetchAfter, so a caller that hangs up must not spend it.
func (c *Client) key(ctx context.Context, kid string) (signingKey, error) {
	if k, done, err := c.cached(kid); done {
		return k, err
	}

	c.fetching.Lock()
	defer c.fetching.Unlock()

	// A fetch that ran while this one waited answers for it.
	if k, done, err := c.cached(kid); done {
		return k, err
	}

	c.mu.Lock()
	c.triedAt = time.Now()
	c.mu.Unlock()

	keys, err := c.fetchKeys(context.WithoutCancel(ctx))

	c.mu.Lock()
	defer c.mu.Unlock()

	if err == nil {
		c.keys, c.fetchedAt = keys, time.Now()
	}

	k, found := c.keys[kid]

	switch {
	case found:
		return k, nil
	case c.keys != nil:
		return signingKey{}, unauthenticated("its key is not in Bot Framework's set")
	default:
		return signingKey{}, err
	}
}

// cached returns the key kid of the cached set when that set answers
// without a fetch, as cachedLocked says.
func (c *Client) cached(kid string) (signingKey, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	k, found := c.keys[kid]
	done, err := c.cachedLocked(time.Now(), found)

	return k, done, err
}

// cachedLocked reports whether the cached set answers for a key it holds
// or lacks (found) at now, without a fetch, and with what error; c.mu is
// held.
//
// +checklocks:c.mu
func (c *Client) cachedLocked(now time.Time, found bool) (bool, error) {
	fresh := c.keys != nil && now.Sub(c.fetchedAt) < keysMaxAge
	recent := now.Sub(c.triedAt) < refetchAfter

	switch {
	case found && (fresh || recent):
		return true, nil
	case recent && c.keys != nil:
		return true, unauthenticated("its key is not in Bot Framework's set")
	case recent:
		return true, fmt.Errorf("bot framework key set: the last fetch failed: %w", port.ErrUnavailable)
	default:
		return false, nil
	}
}

// fetchKeys reads Bot Framework's OpenID metadata and the key set it
// names.
func (c *Client) fetchKeys(ctx context.Context) (map[string]signingKey, error) {
	var meta struct {
		Issuer  string   `json:"issuer"`
		JWKSURI string   `json:"jwks_uri"`
		Algs    []string `json:"id_token_signing_alg_values_supported"`
	}

	if err := c.getJSON(ctx, document{"metadata", metadataURL, maxMetadataBytes}, &meta); err != nil {
		return nil, err
	}

	if u, err := url.Parse(meta.JWKSURI); err != nil || u.Scheme != "https" || meta.Issuer != issuer || !slices.Contains(meta.Algs, "RS256") {
		return nil, fmt.Errorf("bot framework metadata names another issuer, no https key set or no RS256: %w", port.ErrUnavailable)
	}

	var set struct {
		Keys []jwk `json:"keys"`
	}

	if err := c.getJSON(ctx, document{"key set", meta.JWKSURI, maxKeysBytes}, &set); err != nil {
		return nil, err
	}

	return signingKeys(set.Keys)
}

// signingKeys returns the RSA keys of set by ID. A key of another type
// cannot sign RS256, the one algorithm a token may use, so it is left out;
// an RSA key that is not usable fails the whole set.
func signingKeys(set []jwk) (map[string]signingKey, error) {
	keys := make(map[string]signingKey, len(set))

	for _, k := range set {
		if k.Kty != "RSA" {
			continue
		}

		public, err := k.public()
		if err != nil {
			return nil, err
		}

		keys[k.Kid] = signingKey{public: public, endorsements: k.Endorsements}
	}

	if len(keys) == 0 {
		return nil, fmt.Errorf("bot framework key set holds no RSA key: %w", port.ErrUnavailable)
	}

	return keys, nil
}

// jwk is one key of the set, in JWK form with Bot Framework's
// endorsements.
type jwk struct {
	Kty          string   `json:"kty"`
	Kid          string   `json:"kid"`
	N            string   `json:"n"`
	E            string   `json:"e"`
	Endorsements []string `json:"endorsements"`
}

func (k jwk) public() (*rsa.PublicKey, error) {
	n, errN := base64.RawURLEncoding.DecodeString(k.N)
	e, errE := base64.RawURLEncoding.DecodeString(k.E)
	modulus, exponent := new(big.Int).SetBytes(n), new(big.Int).SetBytes(e)

	if k.Kid == "" || errN != nil || errE != nil || modulus.BitLen() < minKeyBits || !exponent.IsInt64() || exponent.Int64() < 3 || exponent.Int64() > 1<<31-1 {
		return nil, fmt.Errorf("bot framework key set holds an RSA key that is not usable: %w", port.ErrUnavailable)
	}

	return &rsa.PublicKey{N: modulus, E: int(exponent.Int64())}, nil
}

// document is a JSON document of Bot Framework's: its URL, at most limit
// bytes, named in errors by label, since the key set's URL is the
// metadata's words.
type document struct {
	label string
	url   string
	limit int64
}

// getJSON reads d into v.
func (c *Client) getJSON(ctx context.Context, d document, v any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.url, http.NoBody)
	if err != nil {
		return fmt.Errorf("bot framework: %w", err)
	}

	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		return fmt.Errorf("bot framework: read the %s: %w", d.label, port.ErrUnavailable)
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("bot framework: the %s answered HTTP %d: %w", d.label, resp.StatusCode, port.ErrUnavailable)
	}

	if err := json.NewDecoder(io.LimitReader(resp.Body, d.limit)).Decode(v); err != nil {
		return fmt.Errorf("bot framework: the %s is no JSON within %d bytes: %w", d.label, d.limit, port.ErrUnavailable)
	}

	return nil
}
