package x_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"gosuda.org/dalbang/internal/fake/xapi"
	"gosuda.org/dalbang/internal/out/x"
	"gosuda.org/dalbang/internal/port"
)

const (
	signInPage  = "https://x.example/i/oauth2/authorize"
	redirectURI = "https://dalbang.example.com/v1/x/oauth/callback"
)

// tokenStore keeps the account's refresh token in memory.
type tokenStore struct {
	mu sync.Mutex
	// +checklocks:mu
	t port.Secret
	// failSets is how many stores fail next, as a full disk fails them.
	// +checklocks:mu
	failSets int
}

func (s *tokenStore) PostingRefreshToken(context.Context) (port.Secret, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.t, nil
}

func (s *tokenStore) SetPostingRefreshToken(_ context.Context, t port.Secret) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.failSets > 0 {
		s.failSets--

		return errors.New("write x-refresh-token.age: no space left on device")
	}

	s.t = t

	return nil
}

func (s *tokenStore) token() port.Secret {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.t
}

// config is the fake X's app and account, with a store that holds a
// refresh token of the account.
func config(api *xapi.Server) (x.Config, *tokenStore) {
	store := &tokenStore{t: port.NewSecret([]byte(api.SignInAccount()))}

	return x.Config{
		AccountID: api.AccountID, ClientID: api.ClientID,
		ClientSecret: port.NewSecret([]byte(api.ClientSecret)), BearerToken: port.NewSecret([]byte(api.BearerToken)),
		Tokens: store,
	}, store
}

func clientOf(api *xapi.Server, cfg x.Config) *x.Client {
	return x.NewClient(cfg, api.URL, signInPage, api.Client.Transport)
}

func newClient(api *xapi.Server) *x.Client {
	cfg, _ := config(api)

	return clientOf(api, cfg)
}

// mentionReads returns the queries of the mentions requests api got.
func mentionReads(api *xapi.Server) []url.Values {
	var reads []url.Values

	for _, r := range api.Requests() {
		if strings.HasSuffix(r.Path, "/mentions") {
			reads = append(reads, r.Query)
		}
	}

	return reads
}

// TestXMentions_firstReadOnlyMarks: a read with no since ID returns no
// post, only the ID of the newest mention there, and asks X for the fewest
// posts it may; a read at that mark returns none.
func TestXMentions_firstReadOnlyMarks(t *testing.T) {
	api := xapi.Start(t)
	ada := api.AddUser("ada_l")

	api.Mention(ada, "older")
	newest := api.Mention(ada, "old")
	c := newClient(api)

	first, err := c.XMentions(t.Context(), "")
	if err != nil || len(first.Posts) != 0 || first.Newest != newest {
		t.Fatalf("a first read = %+v, %v; want no post and newest %s", first, err, newest)
	}

	if q := mentionReads(api)[0]; q.Has("since_id") || q.Get("max_results") != "5" {
		t.Errorf("the first read asked %v, want no since_id and max_results=5", q)
	}

	same, err := c.XMentions(t.Context(), first.Newest)
	if err != nil || len(same.Posts) != 0 || same.Newest != first.Newest {
		t.Errorf("a read at the newest mark = %+v, %v; want no post and the same mark", same, err)
	}
}

// TestXMentions_readsSinceTheMark: a read after a mark asks X for the posts
// since it and returns only those, with author and time.
func TestXMentions_readsSinceTheMark(t *testing.T) {
	api := xapi.Start(t)
	ada := api.AddUser("ada_l")
	mark := api.Mention(ada, "old")
	at := time.Now().UTC().Truncate(time.Second)
	fresh := api.Mention(ada, "new")
	c := newClient(api)

	next, err := c.XMentions(t.Context(), mark)
	if err != nil || len(next.Posts) != 1 {
		t.Fatalf("the read since %s = %+v, %v; want one post", mark, next, err)
	}

	want := []port.XMention{{PostID: fresh, AuthorID: ada, Author: "ada_l", Text: "new", At: next.Posts[0].At}}
	if !slices.Equal(next.Posts, want) || next.Newest != fresh || next.Posts[0].At.Before(at) || mentionReads(api)[0].Get("since_id") != mark {
		t.Errorf("the read since %s = %+v; want only %+v at %v or later", mark, next, want, at)
	}
}

// TestXMentions_pagesOldestFirst: mentions past one page are read page by
// page and returned oldest first.
func TestXMentions_pagesOldestFirst(t *testing.T) {
	api := xapi.Start(t)
	ada := api.AddUser("ada_l")
	api.Mention(ada, "before the mark")
	c := newClient(api)

	mark, err := c.XMentions(t.Context(), "")
	if err != nil {
		t.Fatalf("XMentions: %v", err)
	}

	var want []string
	for i := range 250 {
		want = append(want, api.Mention(ada, strconv.Itoa(i)))
	}

	got, err := c.XMentions(t.Context(), mark.Newest)
	if err != nil {
		t.Fatalf("XMentions: %v", err)
	}

	ids := make([]string, 0, len(got.Posts))
	for _, p := range got.Posts {
		ids = append(ids, p.PostID)
	}

	if !slices.Equal(ids, want) || got.Newest != want[len(want)-1] {
		t.Errorf("the read returned %d posts, newest %s; want the 250 made, oldest first, newest %s", len(ids), got.Newest, want[len(want)-1])
	}
}

// TestXMentions_pageCapKeepsTheNewest: a read past ten pages of 100 keeps
// the newest 1000 mentions and moves past the rest.
func TestXMentions_pageCapKeepsTheNewest(t *testing.T) {
	api := xapi.Start(t)
	ada := api.AddUser("ada_l")
	api.Mention(ada, "before the mark")
	c := newClient(api)

	mark, err := c.XMentions(t.Context(), "")
	if err != nil {
		t.Fatalf("XMentions: %v", err)
	}

	var made []string
	for i := range 1050 {
		made = append(made, api.Mention(ada, strconv.Itoa(i)))
	}

	got, err := c.XMentions(t.Context(), mark.Newest)
	if err != nil || len(got.Posts) != 1000 || got.Posts[0].PostID != made[50] || got.Newest != made[1049] {
		t.Errorf("the read = %d posts, newest %s, %v; want the newest 1000 from %s", len(got.Posts), got.Newest, err, made[50])
	}
}

// serveFixture serves a recorded mentions answer for every request.
func serveFixture(t *testing.T, name string) *httptest.Server {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	}))
	t.Cleanup(srv.Close)

	return srv
}

func fixtureClient(srv *httptest.Server) *x.Client {
	return x.NewClient(x.Config{AccountID: "1", BearerToken: port.NewSecret([]byte(rand.Text()))}, srv.URL, signInPage, srv.Client().Transport)
}

// TestXMentions_recordedPage: a page written to X's schema converts to its
// posts, oldest first, with each text's line breaks made LF and other
// control characters spaces, and an author missing from includes left
// unnamed.
func TestXMentions_recordedPage(t *testing.T) {
	got, err := fixtureClient(serveFixture(t, "mentions-page.json")).XMentions(t.Context(), "1866399999999999999")
	if err != nil {
		t.Fatalf("XMentions: %v", err)
	}

	want := []port.XMention{
		{PostID: "1866400000000000001", AuthorID: "783214", Text: "@dalbang_bot hello", At: time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)},
		{PostID: "1866400000000000002", AuthorID: "2244994945", Author: "ada_l", Text: "@dalbang_bot book the room\nfor 3pm\nplease  [31m", At: time.Date(2026, 12, 9, 15, 4, 5, 0, time.UTC)},
	}

	if got.Newest != "1866400000000000002" || !slices.Equal(got.Posts, want) {
		t.Errorf("the page = %+v; want %+v, newest 1866400000000000002", got, want)
	}

	checkStorable(t, got.Posts)
}

// checkStorable checks that each mention, as the message of an X channel,
// passes the contract's ChannelMessage.Check.
func checkStorable(t *testing.T, posts []port.XMention) {
	t.Helper()

	for _, p := range posts {
		in := port.ChannelInbound{
			ExternalID: p.PostID, From: p.Author, Text: p.Text, ReplyTo: port.ChannelAddress{Conversation: p.PostID}, ReceivedAt: p.At,
		}
		if err := in.Check(port.ChannelX); err != nil {
			t.Errorf("mention %s is no message an adapter may hand over: %v", p.PostID, err)
		}
	}
}

// TestXMentions_keepsLongText: a post longer than the channel text cap
// comes whole, for the server to mask before it cuts it.
func TestXMentions_keepsLongText(t *testing.T) {
	api := xapi.Start(t)
	ada := api.AddUser("ada_l")
	mark := api.Mention(ada, "mark")
	api.Mention(ada, strings.Repeat("é", port.MaxChannelTextRunes+10))

	got, err := newClient(api).XMentions(t.Context(), mark)
	if err != nil || len(got.Posts) != 1 || utf8.RuneCountInString(string(got.Posts[0].Text)) != port.MaxChannelTextRunes+10 {
		t.Fatalf("a long post = %d posts, %v; want one of all %d characters", len(got.Posts), err, port.MaxChannelTextRunes+10)
	}

	checkStorable(t, got.Posts)
}

// TestXMentions_controlCharactersBecomeSpaces: a post's text and its author's
// name are made by port.ChannelText and port.ChannelSender, as every channel
// adapter's are, so a C1 control character such as U+0085 becomes a space like
// an ASCII one and the mention passes ChannelMessage.Check. Kept, a U+0085
// fails it, and the app drops the mention for good.
func TestXMentions_controlCharactersBecomeSpaces(t *testing.T) {
	api := xapi.Start(t)
	ada := api.AddUser("ada\u0085l")
	mark := api.Mention(ada, "mark")
	api.Mention(ada, "one\u0085two\u009bthree\r\nfour\u001b[31m\tfive")

	got, err := newClient(api).XMentions(t.Context(), mark)
	if err != nil || len(got.Posts) != 1 {
		t.Fatalf("the read = %d posts, %v; want one", len(got.Posts), err)
	}

	const author, text = "ada l", "one two three\nfour [31m\tfive"

	if p := got.Posts[0]; p.Author != author || p.Text != text {
		t.Errorf("the mention = author %q, text %q; want %q, %q", p.Author, p.Text, author, text)
	}

	checkStorable(t, got.Posts)
}

// TestXMentions_emptyTimeline: a first read of a timeline with no mention
// marks it, and the read after that mark returns the first mention made
// since, asking X with no since_id.
func TestXMentions_emptyTimeline(t *testing.T) {
	api := xapi.Start(t)
	ada := api.AddUser("ada_l")
	c := newClient(api)

	first, err := c.XMentions(t.Context(), "")
	if err != nil || first.Newest == "" {
		t.Fatalf("a first read of an empty timeline = %+v, %v; want a mark", first, err)
	}

	made := api.Mention(ada, "first")

	next, err := c.XMentions(t.Context(), first.Newest)
	if err != nil || len(next.Posts) != 1 || next.Posts[0].PostID != made || mentionReads(api)[1].Has("since_id") {
		t.Errorf("the read after the empty mark = %+v, %v, asking %v; want the first mention", next, err, mentionReads(api)[1])
	}
}

// TestXMentions_malformedPage: a post without an ID fails the read.
func TestXMentions_malformedPage(t *testing.T) {
	_, err := fixtureClient(serveFixture(t, "mentions-malformed.json")).XMentions(t.Context(), "1866399999999999999")
	if !errors.Is(err, port.ErrUnavailable) {
		t.Errorf("a post without an ID: %v, want ErrUnavailable", err)
	}
}

// TestXMentions_refusedBearer: a Bearer token X refuses fails with
// ErrChannelCredentials, and the error carries neither the token nor X's
// answer, which quotes it.
func TestXMentions_refusedBearer(t *testing.T) {
	api := xapi.Start(t)
	cfg, _ := config(api)
	wrong := rand.Text()
	cfg.BearerToken = port.NewSecret([]byte(wrong))

	_, err := clientOf(api, cfg).XMentions(t.Context(), "")
	if !errors.Is(err, port.ErrChannelCredentials) || strings.Contains(err.Error(), wrong) {
		t.Errorf("a refused token: %v, want ErrChannelCredentials without the token", err)
	}
}

// challenge is the S256 challenge of verifier, from RFC 7636 4.2.
func challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))

	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// link signs user in on the fake X as a browser would, following the
// sign-in URL, and returns the code and the verifier.
func link(t *testing.T, api *xapi.Server, c *x.Client, user string) (string, string) {
	t.Helper()

	verifier := rand.Text() + rand.Text()

	u, err := url.Parse(c.XSignInURL(rand.Text(), challenge(verifier), redirectURI))
	if err != nil {
		t.Fatalf("the sign-in URL: %v", err)
	}

	q := u.Query()

	return api.Consent(user, q.Get("code_challenge"), q.Get("redirect_uri"), q.Get("scope")), verifier
}

// TestXSignInURL: the URL is X's sign-in page with a code response, the
// app's client ID, the redirect, the state, an S256 challenge, and scopes
// to read the account that include no offline.access.
func TestXSignInURL(t *testing.T) {
	api := xapi.Start(t)
	state, verifier := rand.Text(), rand.Text()

	u, err := url.Parse(newClient(api).XSignInURL(state, challenge(verifier), redirectURI))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	want := url.Values{
		"response_type": {"code"}, "client_id": {api.ClientID}, "redirect_uri": {redirectURI}, "state": {state},
		"code_challenge": {challenge(verifier)}, "code_challenge_method": {"S256"}, "scope": {"tweet.read users.read"},
	}

	if base := u.Scheme + "://" + u.Host + u.Path; base != signInPage || u.Query().Encode() != want.Encode() {
		t.Errorf("the sign-in URL is %s, want %s?%s", u, signInPage, want.Encode())
	}
}

// TestXLinkedUser_readsTheAccountAndRevokes: the code and verifier trade
// for a token that names the signed-in account, and the token is revoked
// before XLinkedUser returns.
func TestXLinkedUser_readsTheAccountAndRevokes(t *testing.T) {
	api := xapi.Start(t)
	ada := api.AddUser("ada_l")
	c := newClient(api)
	code, verifier := link(t, api, c, ada)

	got, err := c.XLinkedUser(t.Context(), code, verifier, redirectURI)
	if err != nil || got != (port.XUser{ID: ada, Username: "ada_l"}) {
		t.Fatalf("XLinkedUser = %+v, %v; want ada_l", got, err)
	}

	if live, revoked := api.LiveAccessTokens(), api.Revoked(); len(live) != 0 || len(revoked) != 1 {
		t.Errorf("after the link %d access tokens work and %d were revoked, want none and one", len(live), len(revoked))
	}
}

// TestXLinkedUser_revokesWhenTheReadFails: an account X names in a shape
// that is not an X username fails the link, and the token is revoked all
// the same, and named in no error.
func TestXLinkedUser_revokesWhenTheReadFails(t *testing.T) {
	api := xapi.Start(t)
	odd := api.AddUser("not a username")
	c := newClient(api)
	code, verifier := link(t, api, c, odd)

	_, err := c.XLinkedUser(t.Context(), code, verifier, redirectURI)

	revoked := api.Revoked()
	if !errors.Is(err, port.ErrUnavailable) || len(revoked) != 1 || len(api.LiveAccessTokens()) != 0 || strings.Contains(err.Error(), revoked[0]) {
		t.Errorf("an odd account: %v with %d tokens revoked; want ErrUnavailable, the one token revoked and not named", err, len(revoked))
	}
}

// TestXLinkedUser_refusals: a wrong verifier, a used code and a wrong
// redirect are refused codes, ErrForbidden; a wrong client secret is
// refused credentials. No error carries the code, the verifier or the
// secret, all of which the fake quotes in its answers.
func TestXLinkedUser_refusals(t *testing.T) {
	api := xapi.Start(t)
	ada := api.AddUser("ada_l")
	c := newClient(api)

	code, verifier := link(t, api, c, ada)
	if _, err := c.XLinkedUser(t.Context(), code, rand.Text(), redirectURI); !errors.Is(err, port.ErrForbidden) || strings.Contains(err.Error(), code) {
		t.Errorf("a wrong verifier: %v, want ErrForbidden without the code", err)
	}

	if _, err := c.XLinkedUser(t.Context(), code, verifier, redirectURI); !errors.Is(err, port.ErrForbidden) {
		t.Errorf("a used code: %v, want ErrForbidden", err)
	}

	code, verifier = link(t, api, c, ada)
	if _, err := c.XLinkedUser(t.Context(), code, verifier, redirectURI+"/elsewhere"); !errors.Is(err, port.ErrForbidden) || strings.Contains(err.Error(), verifier) {
		t.Errorf("a wrong redirect: %v, want ErrForbidden without the verifier", err)
	}

	cfg, _ := config(api)
	wrong := rand.Text()
	cfg.ClientSecret = port.NewSecret([]byte(wrong))

	code, verifier = link(t, api, c, ada)
	if _, err := clientOf(api, cfg).XLinkedUser(t.Context(), code, verifier, redirectURI); !errors.Is(err, port.ErrChannelCredentials) || strings.Contains(err.Error(), wrong) {
		t.Errorf("a wrong client secret: %v, want ErrChannelCredentials without the secret", err)
	}
}

// TestReplyX_postsWithARotatingToken: each reply trades the account's
// refresh token, stores the one X gives in its place, and posts as the
// account in reply to the post; the token it traded no longer works.
func TestReplyX_postsWithARotatingToken(t *testing.T) {
	api := xapi.Start(t)
	ada := api.AddUser("ada_l")
	mention := api.Mention(ada, "@dalbang_bot hi")
	cfg, store := config(api)
	c := clientOf(api, cfg)
	first := store.token()

	for range 2 {
		if err := c.ReplyX(t.Context(), mention, port.XConfirmation); err != nil {
			t.Fatalf("ReplyX: %v", err)
		}
	}

	replies := slices.DeleteFunc(api.Posts(), func(p xapi.Post) bool { return p.InReplyTo == "" })
	if len(replies) != 2 || replies[0].AuthorID != api.AccountID || replies[0].InReplyTo != mention || replies[0].Text != port.XConfirmation {
		t.Errorf("the replies are %+v, want two of the account's confirmation to %s", replies, mention)
	}

	if store.token().Equal(first) {
		t.Error("the store holds the refresh token it started with, want the one X gave last")
	}

	stale := cfg
	stale.Tokens = &tokenStore{t: first}

	if err := clientOf(api, stale).ReplyX(t.Context(), mention, port.XConfirmation); !errors.Is(err, port.ErrChannelCredentials) {
		t.Errorf("a reply with the spent refresh token: %v, want ErrChannelCredentials", err)
	}
}

// TestReplyX_keepsATokenXDoesNotReplace: when a trade gives no new
// refresh token, the store keeps the one it holds, which works again.
// TestReplyX_keepsTheNewTokenAStoreLost: a reply whose new refresh token
// the store fails to keep still posts, and the next reply trades that
// token, not the spent one, and stores its successor.
func TestReplyX_keepsTheNewTokenAStoreLost(t *testing.T) {
	api := xapi.Start(t)
	mention := api.Mention(api.AddUser("ada_l"), "@dalbang_bot hi")
	cfg, store := config(api)
	c := clientOf(api, cfg)

	store.mu.Lock()
	store.failSets = 1
	store.mu.Unlock()

	for i := range 2 {
		if err := c.ReplyX(t.Context(), mention, port.XConfirmation); err != nil {
			t.Fatalf("reply %d: %v", i+1, err)
		}
	}

	if err := clientOf(api, cfg).ReplyX(t.Context(), mention, port.XConfirmation); err != nil {
		t.Errorf("a reply after a restart, with the token the second reply stored: %v", err)
	}
}

// TestReplyX_cutReplyKeepsTheNewToken: a reply whose context ends after X
// answered the trade of the refresh token still stores the token X gave,
// so the next reply works.
func TestReplyX_cutReplyKeepsTheNewToken(t *testing.T) {
	api := xapi.Start(t)
	mention := api.Mention(api.AddUser("ada_l"), "@dalbang_bot hi")
	cfg, _ := config(api)
	ctx, cancel := context.WithCancel(t.Context())

	cut := x.NewClient(cfg, api.URL, signInPage, roundTrip(func(req *http.Request) (*http.Response, error) {
		resp, err := api.Client.Transport.RoundTrip(req)
		if err != nil || req.URL.Path != "/2/oauth2/token" {
			return resp, err
		}

		// X has spent the old token; the caller goes before the answer.
		cancel()

		if cause := context.Cause(req.Context()); cause != nil {
			_ = resp.Body.Close()

			return nil, cause
		}

		return resp, nil
	}))

	_ = cut.ReplyX(ctx, mention, port.XConfirmation)

	if err := clientOf(api, cfg).ReplyX(t.Context(), mention, port.XConfirmation); err != nil {
		t.Errorf("a reply after one cut during its trade: %v, want it posted", err)
	}
}

// TestReplyX_refusalIsForbidden: a post X answers with 403, as it answers
// a post that repeats a recent one of the account's, is ErrForbidden, not
// a service out of reach.
func TestReplyX_refusalIsForbidden(t *testing.T) {
	api := xapi.Start(t)
	mention := api.Mention(api.AddUser("ada_l"), "@dalbang_bot hi")
	cfg, _ := config(api)

	refusing := x.NewClient(cfg, api.URL, signInPage, roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/2/tweets" {
			return api.Client.Transport.RoundTrip(req)
		}

		body := `{"detail":"You are not allowed to create a Tweet with duplicate content.","type":"about:blank","title":"Forbidden","status":403}`

		return &http.Response{
			StatusCode: http.StatusForbidden, Header: http.Header{"Content-Type": {"application/problem+json"}},
			Body: io.NopCloser(strings.NewReader(body)), Request: req,
		}, nil
	}))

	if err := refusing.ReplyX(t.Context(), mention, port.XConfirmation); !errors.Is(err, port.ErrForbidden) || errors.Is(err, port.ErrUnavailable) {
		t.Errorf("a post X refused: %v, want ErrForbidden alone", err)
	}
}

// roundTrip is an http.RoundTripper of a function.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestReplyX_keepsATokenXDoesNotReplace(t *testing.T) {
	api := xapi.Start(t)
	api.KeepRefreshTokens()
	mention := api.Mention(api.AddUser("ada_l"), "@dalbang_bot hi")
	cfg, store := config(api)
	first := store.token()
	c := clientOf(api, cfg)

	for range 2 {
		if err := c.ReplyX(t.Context(), mention, port.XConfirmation); err != nil {
			t.Fatalf("ReplyX: %v", err)
		}
	}

	if !store.token().Equal(first) {
		t.Error("the store holds another refresh token, want the one X kept")
	}
}

// answerWith returns resp, an answer of X's token endpoint, with field set
// to value.
func answerWith(resp *http.Response, field, value string) (*http.Response, error) {
	var answer map[string]any

	err := json.NewDecoder(resp.Body).Decode(&answer)
	_ = resp.Body.Close()

	if err != nil {
		return nil, err
	}

	answer[field] = value

	body, err := json.Marshal(answer)
	if err != nil {
		return nil, err
	}

	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))

	return resp, nil
}

// TestReplyX_refusesATokenTooShortToMask: a trade that gives an access token
// or a refresh token shorter than port.MinMaskedBytes, which no mask could
// hide when X echoes it, posts nothing and stores nothing: the reply fails
// as an X that is unavailable.
func TestReplyX_refusesATokenTooShortToMask(t *testing.T) {
	for _, field := range []string{"access_token", "refresh_token"} {
		t.Run(field, func(t *testing.T) {
			api := xapi.Start(t)
			mention := api.Mention(api.AddUser("ada_l"), "@dalbang_bot hi")
			cfg, store := config(api)
			first := store.token()

			c := x.NewClient(cfg, api.URL, signInPage, roundTrip(func(req *http.Request) (*http.Response, error) {
				resp, err := api.Client.Transport.RoundTrip(req)
				if err != nil || req.URL.Path != "/2/oauth2/token" {
					return resp, err
				}

				return answerWith(resp, field, rand.Text()[:port.MinMaskedBytes-1])
			}))

			err := c.ReplyX(t.Context(), mention, port.XConfirmation)
			replies := slices.DeleteFunc(api.Posts(), func(p xapi.Post) bool { return p.InReplyTo == "" })

			if !errors.Is(err, port.ErrUnavailable) || len(replies) != 0 || !store.token().Equal(first) {
				t.Errorf("a short %s: %v with %d replies posted; want ErrUnavailable, none posted and the stored refresh token kept", field, err, len(replies))
			}
		})
	}
}

// TestXLinkedUser_refusesATokenTooShortToMask: an access token shorter than
// port.MinMaskedBytes reads no account: the link fails as an X that is
// unavailable, X is not asked whom the token signs in as, and the token is
// revoked all the same.
func TestXLinkedUser_refusesATokenTooShortToMask(t *testing.T) {
	api := xapi.Start(t)
	ada := api.AddUser("ada_l")
	short := rand.Text()[:port.MinMaskedBytes-1]
	cfg, _ := config(api)

	c := x.NewClient(cfg, api.URL, signInPage, roundTrip(func(req *http.Request) (*http.Response, error) {
		resp, err := api.Client.Transport.RoundTrip(req)
		if err != nil || req.URL.Path != "/2/oauth2/token" {
			return resp, err
		}

		return answerWith(resp, "access_token", short)
	}))
	code, verifier := link(t, api, c, ada)

	_, err := c.XLinkedUser(t.Context(), code, verifier, redirectURI)

	asked := slices.ContainsFunc(api.Requests(), func(r xapi.Request) bool { return r.Path == "/2/users/me" })
	if revoked := api.Revoked(); !errors.Is(err, port.ErrUnavailable) || asked || len(revoked) != 1 || revoked[0] != short {
		t.Errorf("a short access token: %v, X asked who it is: %t, revoked %d; want ErrUnavailable, no ask and the token revoked", err, asked, len(api.Revoked()))
	}
}

// holds reports whether issued lists token.
func holds(issued []port.Secret, token string) bool {
	return slices.ContainsFunc(issued, port.NewSecret([]byte(token)).Equal)
}

// TestIssued_holdsATokenUntilItLapses: after a reply, Issued lists the
// refresh token X gave and the access token the reply posted with. The
// access token goes when the time X named for it ends, or two hours after
// when X named none, and the refresh token stays until X replaces it.
func TestIssued_holdsATokenUntilItLapses(t *testing.T) {
	for _, tc := range []struct {
		name      string
		expiresIn int
		lapses    time.Duration
	}{{"named", 600, 10 * time.Minute}, {"unnamed", 0, 2 * time.Hour}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				access, refresh := rand.Text(), rand.Text()
				answer := map[string]any{"access_token": access, "refresh_token": refresh}

				if tc.expiresIn > 0 {
					answer["expires_in"] = tc.expiresIn
				}

				token, err := json.Marshal(answer)
				if err != nil {
					t.Fatal(err)
				}

				transport := roundTrip(func(req *http.Request) (*http.Response, error) {
					status, body := http.StatusCreated, `{"data":{"id":"1"}}`
					if req.URL.Path == "/2/oauth2/token" {
						status, body = http.StatusOK, string(token)
					}

					return &http.Response{
						StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
						Body: io.NopCloser(strings.NewReader(body)), Request: req,
					}, nil
				})

				cfg := x.Config{
					AccountID: "1", ClientID: "app", ClientSecret: port.NewSecret([]byte(rand.Text())), BearerToken: port.NewSecret([]byte(rand.Text())),
					Tokens: &tokenStore{t: port.NewSecret([]byte(rand.Text()))},
				}
				c := x.NewClient(cfg, "https://api.x.example", signInPage, transport)

				if err := c.ReplyX(t.Context(), "1800000000000000000", port.XConfirmation); err != nil {
					t.Fatalf("ReplyX: %v", err)
				}

				time.Sleep(tc.lapses - time.Second)

				if issued := c.Issued(); !holds(issued, refresh) || !holds(issued, access) {
					t.Errorf("a second before the access token lapses Issued lists %d tokens, want the refresh token and the access token", len(issued))
				}

				time.Sleep(2 * time.Second)

				if issued := c.Issued(); !holds(issued, refresh) || holds(issued, access) {
					t.Errorf("after the access token lapses Issued lists %d tokens, want the refresh token alone", len(issued))
				}
			})
		})
	}
}

// unreadableStore is a store whose refresh token cannot be opened, as one
// sealed to another identity cannot.
type unreadableStore struct{}

func (unreadableStore) PostingRefreshToken(context.Context) (port.Secret, error) {
	return port.Secret{}, errors.New("open the X refresh token: no identity matched")
}

func (unreadableStore) SetPostingRefreshToken(context.Context, port.Secret) error { return nil }

// TestNew_readsTheAccountsToken: a client begins by reading the account's
// refresh token from its store, so Issued lists the token an earlier run
// kept, and it is not made over a store that cannot give one, or gives none
// or one too short to mask, whose error quotes no token.
func TestNew_readsTheAccountsToken(t *testing.T) {
	kept := rand.Text()

	c, err := x.New(x.Config{Tokens: &tokenStore{t: port.NewSecret([]byte(kept))}}, nil)
	if err != nil || !holds(c.Issued(), kept) {
		t.Fatalf("New over a store that holds a token: %v, want a client whose Issued lists it", err)
	}

	short := rand.Text()[:port.MinMaskedBytes-1]

	for name, store := range map[string]x.TokenStore{
		"a token too short": &tokenStore{t: port.NewSecret([]byte(short))},
		"no token":          &tokenStore{},
		"an unreadable one": unreadableStore{},
	} {
		if _, err := x.New(x.Config{Tokens: store}, nil); err == nil || strings.Contains(err.Error(), short) {
			t.Errorf("New over a store with %s: %v, want an error that quotes no token", name, err)
		}
	}
}

// TestXMentions_timesOut: an X that takes the request and never answers
// fails the read once the request's 30 seconds are up.
func TestXMentions_timesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var silent []net.Conn

		transport := &http.Transport{DialTLSContext: func(context.Context, string, string) (net.Conn, error) {
			client, server := net.Pipe()
			silent = append(silent, server)

			return client, nil
		}}
		defer func() {
			for _, conn := range silent {
				_ = conn.Close()
			}
		}()

		c := x.NewClient(x.Config{AccountID: "1", BearerToken: port.NewSecret([]byte(rand.Text()))}, "https://api.x.example", signInPage, transport)
		start := time.Now()

		_, err := c.XMentions(t.Context(), "")
		if !errors.Is(err, port.ErrUnavailable) || time.Since(start) != 30*time.Second {
			t.Errorf("a silent X: %v after %v, want ErrUnavailable after 30s", err, time.Since(start))
		}
	})
}
