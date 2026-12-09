package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"gosuda.org/dalbang/internal/port"
)

// maxTokenAnswerBytes caps what is read of a token endpoint's answer.
const maxTokenAnswerBytes = 64 << 10

// DiscoverMCPAuth follows the MCP authorization specification: the
// protected resource metadata the server's 401 challenge names, then at the
// path of its endpoint, then at its root; then the first authorization
// server it lists, whose metadata must offer PKCE with S256. Every endpoint
// must be https.
func (c *Client) DiscoverMCPAuth(ctx context.Context, serverURL string) (port.MCPAuthServer, error) {
	challenged, scopes := c.challenge(ctx, serverURL)

	prm, err := c.resourceMetadata(ctx, challenged, serverURL)
	if err != nil {
		return port.MCPAuthServer{}, err
	}

	asm, err := c.authServerMetadata(ctx, prm.AuthorizationServers[0])
	if err != nil {
		return port.MCPAuthServer{}, err
	}

	if len(scopes) == 0 {
		scopes = prm.ScopesSupported
	}

	return port.MCPAuthServer{
		Issuer:                asm.Issuer,
		Resource:              prm.Resource,
		Scopes:                scopes,
		AuthorizationEndpoint: asm.AuthorizationEndpoint,
		TokenEndpoint:         asm.TokenEndpoint,
		RegistrationEndpoint:  asm.RegistrationEndpoint,
	}, nil
}

// authServerMetadata returns the metadata of the authorization server
// issuer, which must name https authorization and token endpoints and
// offer PKCE with S256.
func (c *Client) authServerMetadata(ctx context.Context, issuer string) (*oauthex.AuthServerMeta, error) {
	asm, err := auth.GetAuthServerMetadata(ctx, issuer, c.plain)

	switch {
	case err != nil:
		return nil, fmt.Errorf("read the metadata of the authorization server %s: %w", issuer, err)
	case asm == nil:
		return nil, fmt.Errorf("the authorization server %s publishes no metadata", issuer)
	case asm.AuthorizationEndpoint == "" || asm.TokenEndpoint == "":
		return nil, fmt.Errorf("the metadata of the authorization server %s names no authorization or token endpoint", issuer)
	case !slices.Contains(asm.CodeChallengeMethodsSupported, "S256"):
		return nil, fmt.Errorf("the authorization server %s does not offer PKCE with S256", issuer)
	}

	return asm, checkHTTPS(issuer, asm.AuthorizationEndpoint, asm.TokenEndpoint, asm.RegistrationEndpoint)
}

// checkHTTPS refuses an endpoint of issuer's that is not https; an empty
// one names none.
func checkHTTPS(issuer string, endpoints ...string) error {
	for _, endpoint := range endpoints {
		if u, err := url.Parse(endpoint); endpoint != "" && (err != nil || u.Scheme != "https") {
			return fmt.Errorf("the authorization server %s names an endpoint that is not https: %q", issuer, endpoint)
		}
	}

	return nil
}

// challenge asks serverURL without credentials and returns the resource
// metadata URL and the scopes its 401 challenge names, empty when it names
// none.
func (c *Client) challenge(ctx context.Context, serverURL string) (string, []string) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, serverURL, http.NoBody)
	if err != nil {
		return "", nil
	}

	req.Header.Set("Accept", "application/json, text/event-stream")

	resp, err := c.base.RoundTrip(req)
	if err != nil {
		return "", nil
	}

	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusUnauthorized {
		return "", nil
	}

	cs, err := oauthex.ParseWWWAuthenticate(resp.Header.Values("WWW-Authenticate"))
	if err != nil {
		return "", nil
	}

	for _, ch := range cs {
		if strings.EqualFold(ch.Scheme, "Bearer") {
			return ch.Params["resource_metadata"], strings.Fields(ch.Params["scope"])
		}
	}

	return "", nil
}

// resourceMetadata returns the first protected resource metadata found at
// challenged, then at the path of serverURL, then at its root, each
// describing the resource it was asked for. The metadata must name an
// authorization server.
func (c *Client) resourceMetadata(ctx context.Context, challenged, serverURL string) (*oauthex.ProtectedResourceMetadata, error) {
	u, err := url.Parse(serverURL)
	if err != nil {
		return nil, fmt.Errorf("the server URL: %w", err)
	}

	root := url.URL{Scheme: u.Scheme, Host: u.Host}
	atPath := root
	atPath.Path = "/.well-known/oauth-protected-resource/" + strings.TrimLeft(u.Path, "/")
	atRoot := root
	atRoot.Path = "/.well-known/oauth-protected-resource"

	candidates := []struct{ metadata, resource string }{
		{challenged, serverURL},
		{atPath.String(), serverURL},
		{atRoot.String(), root.String()},
	}

	var errs []error

	for _, cand := range candidates {
		if cand.metadata == "" {
			continue
		}

		prm, err := oauthex.GetProtectedResourceMetadata(ctx, cand.metadata, cand.resource, c.plain)

		switch {
		case err != nil:
			errs = append(errs, err)
		case prm == nil:
		case len(prm.AuthorizationServers) == 0:
			return nil, errors.New("the server's protected resource metadata names no authorization server")
		default:
			return prm, nil
		}
	}

	return nil, fmt.Errorf("the server publishes no protected resource metadata: %w", errors.Join(errs...))
}

// RegisterMCPClient registers a confidential client that authenticates to
// the token endpoint with HTTP Basic, or a public one when the
// authorization server issues no secret.
func (c *Client) RegisterMCPClient(ctx context.Context, as port.MCPAuthServer, redirectURI string) (port.MCPOAuthClient, error) {
	if as.RegistrationEndpoint == "" {
		return port.MCPOAuthClient{}, fmt.Errorf("the authorization server %s offers no dynamic client registration", as.Issuer)
	}

	reg, err := oauthex.RegisterClient(ctx, as.RegistrationEndpoint, &oauthex.ClientRegistrationMetadata{
		RedirectURIs:            []string{redirectURI},
		TokenEndpointAuthMethod: "client_secret_basic",
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		ResponseTypes:           []string{"code"},
		ClientName:              "dalbang",
	}, c.plain)
	if err != nil {
		return port.MCPOAuthClient{}, fmt.Errorf("register with %s: %w", as.Issuer, err)
	}

	method := reg.TokenEndpointAuthMethod
	if reg.ClientSecret == "" {
		method = "none"
	}

	if method != "client_secret_basic" && method != "none" && method != "" {
		return port.MCPOAuthClient{}, fmt.Errorf("the authorization server %s registered a client that authenticates by %q, not client_secret_basic", as.Issuer, method)
	}

	return port.MCPOAuthClient{ID: reg.ClientID, Secret: port.NewSecret([]byte(reg.ClientSecret))}, nil
}

// MCPSignInURL builds the authorization request of the authorization code
// grant.
func (c *Client) MCPSignInURL(req port.MCPAuthorization) string {
	as := req.AuthServer
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {req.Client.ID},
		"redirect_uri":          {req.RedirectURI},
		"state":                 {req.State},
		"code_challenge":        {challengeOf(req.Verifier)},
		"code_challenge_method": {"S256"},
		"resource":              {as.Resource},
	}
	if len(req.Scopes) > 0 {
		q.Set("scope", strings.Join(req.Scopes, " "))
	}

	sep := "?"
	if strings.Contains(as.AuthorizationEndpoint, "?") {
		sep = "&"
	}

	return as.AuthorizationEndpoint + sep + q.Encode()
}

// challengeOf is the S256 code challenge of verifier (RFC 7636).
func challengeOf(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))

	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// ExchangeMCPCode makes the token request of the authorization code grant.
func (c *Client) ExchangeMCPCode(ctx context.Context, req port.MCPAuthorization, code string) (port.MCPTokens, error) {
	return c.token(ctx, req.AuthServer, req.Client, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {req.RedirectURI},
		"code_verifier": {req.Verifier},
	})
}

// RefreshMCPTokens makes the token request of the refresh token grant.
func (c *Client) RefreshMCPTokens(ctx context.Context, as port.MCPAuthServer, client port.MCPOAuthClient, refresh port.Secret) (port.MCPTokens, error) {
	form := url.Values{"grant_type": {"refresh_token"}}
	_ = refresh.Use(func(v []byte) error {
		form.Set("refresh_token", string(v))

		return nil
	})

	tokens, err := c.token(ctx, as, client, form)
	if err == nil && tokens.Refresh.IsZero() {
		tokens.Refresh = refresh
	}

	return tokens, err
}

// tokenAnswer is a token endpoint's answer, a success (RFC 6749 section
// 5.1) or an error (section 5.2).
type tokenAnswer struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Error        string `json:"error"`
}

// token posts form, with the client's credentials and the resource
// indicator, to as's token endpoint.
func (c *Client) token(ctx context.Context, as port.MCPAuthServer, client port.MCPOAuthClient, form url.Values) (port.MCPTokens, error) {
	form.Set("resource", as.Resource)

	if client.Secret.IsZero() {
		form.Set("client_id", client.ID)
	}

	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, as.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return port.MCPTokens{}, fmt.Errorf("the token endpoint: %w", err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	_ = client.Secret.Use(func(v []byte) error {
		if len(v) > 0 {
			req.SetBasicAuth(url.QueryEscape(client.ID), url.QueryEscape(string(v)))
		}

		return nil
	})

	resp, err := c.base.RoundTrip(req)
	if err != nil {
		return port.MCPTokens{}, fmt.Errorf("ask %s for tokens: %w", as.Issuer, err)
	}
	defer resp.Body.Close()

	return tokensOf(resp, as.Issuer)
}

// tokensOf reads the token endpoint's answer resp, a success or an error;
// a refused grant or client is ErrMCPGrantRefused.
func tokensOf(resp *http.Response, issuer string) (port.MCPTokens, error) {
	var ans tokenAnswer
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxTokenAnswerBytes)).Decode(&ans); err != nil {
		return port.MCPTokens{}, fmt.Errorf("the token endpoint of %s answered %s, which is not a token answer: %w", issuer, resp.Status, err)
	}

	switch {
	case ans.Error == "invalid_grant" || ans.Error == "invalid_client":
		return port.MCPTokens{}, fmt.Errorf("%w: %s refused it with %s", port.ErrMCPGrantRefused, issuer, ans.Error)
	case resp.StatusCode != http.StatusOK || ans.Error != "":
		return port.MCPTokens{}, fmt.Errorf("the token endpoint of %s answered %s, error %q", issuer, resp.Status, ans.Error)
	case ans.AccessToken == "" || !strings.EqualFold(ans.TokenType, "bearer"):
		return port.MCPTokens{}, fmt.Errorf("the token endpoint of %s answered no bearer token", issuer)
	}

	tokens := port.MCPTokens{Access: port.NewSecret([]byte(ans.AccessToken)), Refresh: port.NewSecret([]byte(ans.RefreshToken))}
	if ans.ExpiresIn > 0 {
		tokens.Expiry = time.Now().Add(time.Duration(ans.ExpiresIn) * time.Second)
	}

	return tokens, nil
}
