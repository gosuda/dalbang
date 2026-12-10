// Package x talks to the X API v2 as the deployment's X account and app: it
// reads the account's mentions, replies to a post, and links a person's X
// account by OAuth 2.0 with PKCE. It hides X's endpoints and JSON, its OAuth
// 2.0 exchanges, and the rotation of the account's refresh token.
//
// X takes an app-only Bearer token for the mentions timeline, but creating
// a post needs a user token of the account. OAuth 1.0a user tokens are
// disabled for new apps and retire on 2027-03-31, so the account posts with
// an OAuth 2.0 user token, which lives two hours and comes from a refresh
// token. The client trades the refresh token for each reply, and hands any
// new one X gives in its place to its TokenStore: X's documents do not say
// whether it rotates them, and RFC 6749 6 allows both.
package x

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gosuda.org/dalbang/internal/port"
)

const (
	apiBase      = "https://api.x.com"
	authorizeURL = "https://x.com/i/oauth2/authorize"
	// requestTimeout bounds one request to X.
	requestTimeout = 30 * time.Second
	// maxAnswerBytes caps an answer X sends; a page of 100 posts is far
	// smaller.
	maxAnswerBytes = 4 << 20
	// pageSize is the most posts X returns in a page; minPageSize the
	// fewest a request may ask for.
	pageSize    = 100
	minPageSize = 5
	// maxPages caps the pages one read takes. Mentions past them, older
	// than what the read returns, are lost: the read moves past them.
	maxPages = 10
	// linkScopes are what a link asks of the person: reading their own
	// account, which GET /2/users/me needs. No offline.access, so X gives
	// no refresh token.
	linkScopes = "tweet.read users.read"
	// maxPostIDBytes is the length of X's post and user IDs, which its
	// OpenAPI document gives as ^[0-9]{1,19}$.
	maxPostIDBytes = 19
	// emptyMark is the mark of a timeline that held no mention when it was
	// read: no post has ID 0, so a read after it asks for every mention.
	emptyMark = "0"
)

// TokenStore keeps the refresh token the deployment's account posts with,
// sealed. When a trade gives a new one, the old one may no longer work, so
// the client stores the new one before it posts.
type TokenStore interface {
	PostingRefreshToken(ctx context.Context) (port.Secret, error)
	SetPostingRefreshToken(ctx context.Context, t port.Secret) error
}

// Config is the deployment's X app and account, from the operator's
// config. ClientSecret and BearerToken are deployment secrets.
type Config struct {
	// AccountID is the user ID of the deployment's account.
	AccountID string
	// ClientID and ClientSecret are the app's OAuth 2.0 credentials, of a
	// confidential client.
	ClientID     string
	ClientSecret port.Secret
	// BearerToken is the app-only token that reads mentions.
	BearerToken port.Secret
	// Tokens keeps the refresh token the account posts with.
	Tokens TokenStore
}

// Client talks to X with one Config.
type Client struct {
	cfg       Config
	base      string
	authorize string
	transport http.RoundTripper
	// refreshing makes replies trade the refresh token one at a time, as
	// each trade spends the token the next one needs.
	refreshing sync.Mutex
	// unstored is a refresh token X gave that the store failed to keep.
	// The next trade spends it in place of the stored one, which X has
	// spent, and stores its successor.
	//
	// +checklocks:refreshing
	unstored port.Secret
}

var _ port.X = (*Client)(nil)

// New returns a Client of api.x.com over transport.
func New(cfg Config, transport http.RoundTripper) *Client {
	return newClient(cfg, apiBase, authorizeURL, transport)
}

// newClient returns a Client of base and the sign-in page authorize, over
// transport. It sends each request once, following no redirect, which
// would carry a token to wherever it pointed.
func newClient(cfg Config, base, authorize string, transport http.RoundTripper) *Client {
	return &Client{cfg: cfg, base: base, authorize: authorize, transport: transport}
}

// timeline is a page of the mentions timeline.
type timeline struct {
	Data     []post `json:"data"`
	Includes struct {
		Users []user `json:"users"`
	} `json:"includes"`
	Meta struct {
		NewestID  string `json:"newest_id"`
		NextToken string `json:"next_token"`
	} `json:"meta"`
}

type post struct {
	ID        string    `json:"id"`
	AuthorID  string    `json:"author_id"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"created_at"`
}

type user struct {
	ID       string `json:"id"`
	Username string `json:"username"`
}

// XMentions reads the mentions timeline of the account after sinceID,
// newest page first, and returns its posts oldest first. An empty sinceID
// reads the smallest page X allows and keeps only its newest ID, or
// emptyMark when the timeline holds no mention.
func (c *Client) XMentions(ctx context.Context, sinceID string) (port.XMentions, error) {
	switch {
	case sinceID == "":
		return c.markMentions(ctx)
	case !isID(sinceID):
		return port.XMentions{}, fmt.Errorf("x: since ID %q is not a post ID", sinceID)
	default:
		return c.mentionsSince(ctx, sinceID)
	}
}

func (c *Client) mentionsPage(ctx context.Context, q url.Values) (timeline, error) {
	var page timeline

	err := c.call(ctx, request{method: http.MethodGet, path: "/2/users/" + url.PathEscape(c.cfg.AccountID) + "/mentions", query: q, auth: bearer(c.cfg.BearerToken)}, &page)
	if err != nil {
		return timeline{}, apiError("read the mentions", err)
	}

	return page, checkNewest(page.Meta.NewestID)
}

// markMentions returns only the ID of the newest mention.
func (c *Client) markMentions(ctx context.Context) (port.XMentions, error) {
	page, err := c.mentionsPage(ctx, url.Values{"max_results": {strconv.Itoa(minPageSize)}})
	if err != nil {
		return port.XMentions{}, err
	}

	return port.XMentions{Newest: cmp.Or(page.Meta.NewestID, emptyMark)}, nil
}

// mentionsSince reads up to maxPages pages after sinceID.
func (c *Client) mentionsSince(ctx context.Context, sinceID string) (port.XMentions, error) {
	q := url.Values{
		"max_results": {strconv.Itoa(pageSize)},
		"post.fields": {"author_id,created_at"}, "expansions": {"author_id"}, "user.fields": {"username"},
	}
	if sinceID != emptyMark {
		q.Set("since_id", sinceID)
	}

	got := port.XMentions{Newest: sinceID}

	for range maxPages {
		page, err := c.mentionsPage(ctx, q)
		if err != nil {
			return port.XMentions{}, err
		}

		posts, err := mentionsOf(page)
		if err != nil {
			return port.XMentions{}, err
		}

		if len(got.Posts) == 0 && page.Meta.NewestID != "" {
			got.Newest = page.Meta.NewestID
		}

		got.Posts = append(got.Posts, posts...)

		if page.Meta.NextToken == "" {
			break
		}

		q.Set("pagination_token", page.Meta.NextToken)
	}

	slices.Reverse(got.Posts)

	return got, nil
}

func checkNewest(id string) error {
	if id != "" && !isID(id) {
		return fmt.Errorf("%w: X named a newest mention that is not a post ID", port.ErrUnavailable)
	}

	return nil
}

// mentionsOf converts a page's posts, newest first as X sends them.
func mentionsOf(page timeline) ([]port.XMention, error) {
	usernames := map[string]string{}
	for _, u := range page.Includes.Users {
		usernames[u.ID] = u.Username
	}

	mentions := make([]port.XMention, 0, len(page.Data))

	for _, p := range page.Data {
		if !isID(p.ID) || !isID(p.AuthorID) || p.CreatedAt.IsZero() {
			return nil, fmt.Errorf("%w: X sent a mention without a post ID, author ID or time", port.ErrUnavailable)
		}

		mentions = append(mentions, port.XMention{
			PostID: p.ID, AuthorID: p.AuthorID,
			Author: port.UntrustedText(cleanLine(usernames[p.AuthorID], port.MaxChannelSenderRunes)),
			Text:   port.UntrustedText(cleanText(p.Text, port.MaxChannelTextRunes)),
			At:     p.CreatedAt,
		})
	}

	return mentions, nil
}

// ReplyX posts text as the account's reply to post postID.
func (c *Client) ReplyX(ctx context.Context, postID, text string) error {
	if !isID(postID) {
		return fmt.Errorf("x: %q is not a post ID", postID)
	}

	access, err := c.postingToken(ctx)
	if err != nil {
		return err
	}

	body, err := json.Marshal(map[string]any{"text": text, "reply": map[string]string{"in_reply_to_tweet_id": postID}})
	if err != nil {
		return err
	}

	if err := c.call(ctx, request{method: http.MethodPost, path: "/2/tweets", auth: bearer(access), body: jsonBody(body)}, nil); err != nil {
		return apiError("post the reply", err)
	}

	return nil
}

// tokens is the answer of X's token endpoint.
type tokens struct {
	AccessToken  port.Secret `json:"access_token"`
	RefreshToken port.Secret `json:"refresh_token"`
}

// postingToken trades the account's refresh token for an access token,
// and stores the refresh token X gives in its place. The trade and the
// store run to their end though ctx ends, since X spends the old token as
// it answers: a reply cut short must not lose the new one. A new token
// the store cannot keep stays in memory for the next trade, the log says
// so, and the reply goes on.
func (c *Client) postingToken(ctx context.Context) (port.Secret, error) {
	c.refreshing.Lock()
	defer c.refreshing.Unlock()

	ctx = context.WithoutCancel(ctx)

	refresh := c.unstored
	if refresh.IsZero() {
		stored, err := c.cfg.Tokens.PostingRefreshToken(ctx)
		if err != nil {
			return port.Secret{}, fmt.Errorf("x: open the account's refresh token: %w", err)
		}

		refresh = stored
	}

	var got tokens

	err := refresh.Use(func(v []byte) error {
		return c.call(ctx, c.appRequest("/2/oauth2/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {string(v)}}), &got)
	})

	switch {
	case statusIs(err, http.StatusBadRequest):
		return port.Secret{}, fmt.Errorf("%w: X refused the account's refresh token; the operator signs the account in again", port.ErrChannelCredentials)
	case err != nil:
		return port.Secret{}, apiError("renew the account's token", err)
	case got.AccessToken.IsZero():
		return port.Secret{}, fmt.Errorf("%w: X renewed the account's token without an access token", port.ErrUnavailable)
	case got.RefreshToken.IsZero():
		return got.AccessToken, nil
	}

	c.unstored = got.RefreshToken

	if err := c.cfg.Tokens.SetPostingRefreshToken(ctx, got.RefreshToken); err != nil {
		slog.ErrorContext(ctx, "the X account's new refresh token could not be stored; it is kept in memory until a store works", "err", err)

		return got.AccessToken, nil
	}

	c.unstored = port.Secret{}

	return got.AccessToken, nil
}

// XSignInURL returns X's sign-in page for a link, with an S256 challenge.
func (c *Client) XSignInURL(state, challenge, redirectURI string) string {
	return c.authorize + "?" + url.Values{
		"response_type": {"code"}, "client_id": {c.cfg.ClientID}, "redirect_uri": {redirectURI},
		"scope": {linkScopes}, "state": {state}, "code_challenge": {challenge}, "code_challenge_method": {"S256"},
	}.Encode()
}

// XLinkedUser trades code and verifier for an access token, reads the
// account it signs in as, and revokes it, whether the read worked or not.
// A code X refuses fails with ErrForbidden.
func (c *Client) XLinkedUser(ctx context.Context, code, verifier, redirectURI string) (port.XUser, error) {
	var got tokens

	err := c.call(ctx, c.appRequest("/2/oauth2/token", url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirectURI}, "code_verifier": {verifier},
	}), &got)

	switch {
	case statusIs(err, http.StatusBadRequest):
		return port.XUser{}, fmt.Errorf("%w: X refused the sign-in's code", port.ErrForbidden)
	case err != nil:
		return port.XUser{}, apiError("trade the sign-in's code", err)
	case got.AccessToken.IsZero():
		return port.XUser{}, fmt.Errorf("%w: X traded the code for no access token", port.ErrUnavailable)
	}

	u, readErr := c.me(ctx, got.AccessToken)
	// The revoke runs even when ctx ended, so no token of the person stays
	// live; call bounds it with its own timeout.
	if err := c.revokeToken(context.WithoutCancel(ctx), got.AccessToken); err != nil {
		return port.XUser{}, errors.Join(readErr, err)
	}

	return u, readErr
}

func (c *Client) me(ctx context.Context, access port.Secret) (port.XUser, error) {
	var answer struct {
		Data user `json:"data"`
	}

	if err := c.call(ctx, request{method: http.MethodGet, path: "/2/users/me", auth: bearer(access)}, &answer); err != nil {
		return port.XUser{}, apiError("read the signed-in account", err)
	}

	u := port.XUser{ID: answer.Data.ID, Username: answer.Data.Username}
	if (port.XChannel{UserID: u.ID, Username: u.Username}).Validate() != nil || len(u.ID) > maxPostIDBytes {
		return port.XUser{}, fmt.Errorf("%w: X named an account without a user ID or username", port.ErrUnavailable)
	}

	return u, nil
}

func (c *Client) revokeToken(ctx context.Context, access port.Secret) error {
	err := access.Use(func(v []byte) error {
		return c.call(ctx, c.appRequest("/2/oauth2/revoke", url.Values{"token": {string(v)}, "token_type_hint": {"access_token"}}), nil)
	})
	if err != nil {
		return apiError("revoke the sign-in's token", err)
	}

	return nil
}

// appAuth signs a request in as the app: HTTP Basic with the client ID and
// secret, as X wants of a confidential client.
func (c *Client) appAuth(r *http.Request) error {
	return c.cfg.ClientSecret.Use(func(v []byte) error {
		r.SetBasicAuth(c.cfg.ClientID, string(v))

		return nil
	})
}

func bearer(t port.Secret) func(*http.Request) error {
	return func(r *http.Request) error {
		return t.Use(func(v []byte) error {
			r.Header.Set("Authorization", "Bearer "+string(v))

			return nil
		})
	}
}

// request is one request to X.
type request struct {
	method string
	path   string
	query  url.Values
	// auth signs the request in.
	auth func(*http.Request) error
	body *body
}

// body is a request body and its content type.
type body struct {
	content     string
	contentType string
}

// appRequest is a form POST to path signed in as the app.
func (c *Client) appRequest(path string, form url.Values) request {
	return request{method: http.MethodPost, path: path, auth: c.appAuth, body: &body{content: form.Encode(), contentType: "application/x-www-form-urlencoded"}}
}

func jsonBody(b []byte) *body { return &body{content: string(b), contentType: "application/json"} }

// statusError is an answer of X that is not a success. It keeps only the
// status: X's words can quote the token it refused.
type statusError struct{ status int }

func (e *statusError) Error() string { return "X answered " + strconv.Itoa(e.status) }

func statusIs(err error, status int) bool {
	var s *statusError

	return errors.As(err, &s) && s.status == status
}

// apiError says which step failed and how, in the port's terms: a refused
// token is ErrChannelCredentials, a call X refused ErrForbidden, anything
// else ErrUnavailable.
func apiError(step string, err error) error {
	switch {
	case statusIs(err, http.StatusUnauthorized):
		return fmt.Errorf("%w: %s: %w", port.ErrChannelCredentials, step, err)
	case statusIs(err, http.StatusForbidden):
		// X answered and refused this call, as it refuses a post that
		// repeats one of the account's recent posts.
		return fmt.Errorf("%w: %s: %w", port.ErrForbidden, step, err)
	default:
		return fmt.Errorf("%w: %s: %w", port.ErrUnavailable, step, err)
	}
}

// call sends r once, within requestTimeout, and decodes a 2xx answer into
// out, when out is set.
func (c *Client) call(ctx context.Context, r request, out any) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	req, err := c.newRequest(ctx, r)
	if err != nil {
		return err
	}

	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		// The request's URL carries no token, so the error carries none.
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	switch {
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return &statusError{status: resp.StatusCode}
	case out == nil:
		return nil
	case json.NewDecoder(io.LimitReader(resp.Body, maxAnswerBytes)).Decode(out) != nil:
		return errors.New("X's answer is not the JSON it documents")
	default:
		return nil
	}
}

func (c *Client) newRequest(ctx context.Context, r request) (*http.Request, error) {
	target := c.base + r.path
	if len(r.query) > 0 {
		target += "?" + r.query.Encode()
	}

	var content io.Reader
	if r.body != nil {
		content = strings.NewReader(r.body.content)
	}

	req, err := http.NewRequestWithContext(ctx, r.method, target, content)
	if err != nil {
		return nil, err
	}

	if r.body != nil {
		req.Header.Set("Content-Type", r.body.contentType)
	}

	return req, r.auth(req)
}

// isID reports whether s is an X post or user ID: 1 to 19 decimal digits.
func isID(s string) bool {
	return s != "" && len(s) <= maxPostIDBytes && !strings.ContainsFunc(s, func(r rune) bool { return r < '0' || r > '9' })
}

// cleanLine cuts s to maxRunes and puts a space for each control
// character, so it is one line.
func cleanLine(s string, maxRunes int) string {
	return cut(strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}

		return r
	}, strings.ToValidUTF8(s, string(utf8.RuneError))), maxRunes)
}

// cleanText cuts s to maxRunes, turns CR LF and a lone CR into LF, and puts
// a space for each other control character but tab and LF.
func cleanText(s string, maxRunes int) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, string(utf8.RuneError)), "\r\n", "\n")

	return cut(strings.Map(func(r rune) rune {
		switch {
		case r == '\r':
			return '\n'
		case r == '\t', r == '\n':
			return r
		case r < ' ' || r == 0x7f:
			return ' '
		default:
			return r
		}
	}, s), maxRunes)
}

func cut(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}

	return string([]rune(s)[:maxRunes])
}
