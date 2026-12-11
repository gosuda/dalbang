// Package xapi is an in-process fake of the X API v2 for tests, served over
// a local TLS server or as a handler on a test's own network. It speaks the wire format of X's OpenAPI document
// (https://api.x.com/2/openapi.json) and its OAuth 2.0 guide, not the
// client it tests: the mentions timeline with since_id and paging, post
// creation, the OAuth 2.0 token endpoint with PKCE and rotating refresh
// tokens, revocation, and the signed-in user. It records every request, and
// its error answers quote the token they refused, as a careless server
// could, so a test sees a client that passes them on.
package xapi

import (
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// firstPostID is the ID of the first post the fake makes: an ID of X's
// size, 19 digits.
const firstPostID uint64 = 1_800_000_000_000_000_000

// accessLifetime is how long an access token lives, as X's OAuth 2.0
// guide says: two hours.
const accessLifetime = 2 * time.Hour

// Server is a fake X with one deployment account and the app the server
// under test signs in as.
type Server struct {
	// URL is the API's base, as https://api.x.com is X's.
	URL string
	// Client trusts the server's certificate.
	Client *http.Client
	// AccountID is the user ID of the deployment's account.
	AccountID string
	// ClientID, ClientSecret and BearerToken are the app's credentials,
	// made at run time.
	ClientID     string
	ClientSecret string
	BearerToken  string

	mux *http.ServeMux

	mu sync.Mutex
	// +checklocks:mu
	nextPost uint64
	// +checklocks:mu
	nextUser uint64
	// +checklocks:mu
	usernames map[string]string
	// +checklocks:mu
	posts []Post
	// +checklocks:mu
	grants map[string]grant
	// +checklocks:mu
	access map[string]token
	// +checklocks:mu
	refresh map[string]string
	// +checklocks:mu
	revoked []string
	// +checklocks:mu
	requests []Request
	// +checklocks:mu
	keepRefresh bool
}

// Post is a post on the fake X.
type Post struct {
	ID        string
	AuthorID  string
	Text      string
	InReplyTo string
	CreatedAt time.Time
}

// Request is a request the fake got.
type Request struct {
	Method string
	Path   string
	Query  url.Values
}

// grant is an authorization code a user's consent made.
type grant struct {
	userID, challenge, redirectURI, scope string
}

// token is a live access token.
type token struct {
	userID  string
	expires time.Time
}

// New makes a fake X that serves as a handler, for a test that serves it on
// its own network, as https://api.x.com: URL and Client stay empty.
func New() *Server {
	s := &Server{
		ClientID: rand.Text(), ClientSecret: rand.Text(), BearerToken: rand.Text(),
		nextPost: firstPostID, nextUser: 2_244_994_945,
		usernames: map[string]string{}, grants: map[string]grant{}, access: map[string]token{}, refresh: map[string]string{},
	}
	s.AccountID = s.AddUser("dalbang_bot")

	mux := http.NewServeMux()
	mux.HandleFunc("GET /2/users/{id}/mentions", s.mentions)
	mux.HandleFunc("GET /2/users/me", s.me)
	mux.HandleFunc("POST /2/tweets", s.createPost)
	mux.HandleFunc("POST /2/oauth2/token", s.token)
	mux.HandleFunc("POST /2/oauth2/revoke", s.revoke)
	s.mux = mux

	return s
}

// ServeHTTP records r and answers it as X would.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, Request{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query()})
	s.mu.Unlock()
	s.mux.ServeHTTP(w, r)
}

// Start serves a fake X over local TLS until tb ends.
func Start(tb testing.TB) *Server {
	tb.Helper()

	s := New()
	srv := httptest.NewTLSServer(s)
	tb.Cleanup(srv.Close)

	s.URL, s.Client = srv.URL, srv.Client()

	return s
}

// AddUser makes an account named username and returns its user ID.
func (s *Server) AddUser(username string) string {
	s.mu.Lock()
	defer s.mu.Unlock()

	id := strconv.FormatUint(s.nextUser, 10)
	s.nextUser++
	s.usernames[id] = username

	return id
}

// Mention makes a post by author that mentions the deployment's account,
// and returns its ID. Each post has a higher ID than the one before, as X's
// do.
func (s *Server) Mention(author, text string) string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.post(author, text, "")
}

// +checklocks:s.mu
func (s *Server) post(author, text, inReplyTo string) string {
	id := strconv.FormatUint(s.nextPost, 10)
	s.nextPost++
	s.posts = append(s.posts, Post{ID: id, AuthorID: author, Text: text, InReplyTo: inReplyTo, CreatedAt: time.Now().UTC().Truncate(time.Second)})

	return id
}

// Consent is user userID allowing the app on X's sign-in page, for a
// sign-in with challenge, an S256 PKCE challenge, and scope, a
// space-separated list. It returns the code X's redirect to redirectURI
// carries.
func (s *Server) Consent(userID, challenge, redirectURI, scope string) string {
	s.mu.Lock()
	defer s.mu.Unlock()

	code := rand.Text()
	s.grants[code] = grant{userID: userID, challenge: challenge, redirectURI: redirectURI, scope: scope}

	return code
}

// SignInAccount is the deployment's account allowing the app with
// offline.access, as its operator does once; it returns the refresh token.
func (s *Server) SignInAccount() string {
	refresh, account := rand.Text(), s.AccountID

	s.mu.Lock()
	defer s.mu.Unlock()

	s.refresh[refresh] = account

	return refresh
}

// KeepRefreshTokens makes a refresh token work again after it is used,
// with no new one given in its place, as a server that does not rotate
// them answers (RFC 6749 6).
func (s *Server) KeepRefreshTokens() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.keepRefresh = true
}

// Posts returns every post, oldest first.
func (s *Server) Posts() []Post {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.posts)
}

// Requests returns every request the fake got, in order.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.requests)
}

// Revoked returns the tokens revoked, in order.
func (s *Server) Revoked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.revoked)
}

// LiveAccessTokens returns the access tokens that still work.
func (s *Server) LiveAccessTokens() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	var live []string

	for t, info := range s.access {
		if time.Now().Before(info.expires) {
			live = append(live, t)
		}
	}

	return live
}

func (s *Server) mentions(w http.ResponseWriter, r *http.Request) {
	bearer, ok := s.bearer(w, r, true)
	if !ok {
		return
	}

	q := r.URL.Query()

	maxResults, since, detail := readTimelineQuery(q)
	if detail != "" {
		problem(w, http.StatusBadRequest, "Invalid Request", detail)

		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.usernames[r.PathValue("id")]; !ok {
		problem(w, http.StatusNotFound, "Not Found Error", "Could not find user with id: ["+r.PathValue("id")+"] for "+bearer)

		return
	}

	var found []Post

	for _, p := range slices.Backward(s.posts) {
		if id, _ := parseID(p.ID); id > since && p.InReplyTo == "" {
			found = append(found, p)
		}
	}

	offset, ok := pageOffset(q.Get("pagination_token"), len(found))
	if !ok {
		problem(w, http.StatusBadRequest, "Invalid Request", "The 'pagination_token' query parameter is not one")

		return
	}

	page := found[offset:min(len(found), offset+maxResults)]
	writeJSON(w, http.StatusOK, s.timeline(page, q, offset+len(page) < len(found), offset+len(page)))
}

// readTimelineQuery reads max_results, 10 when it is missing, and since_id,
// or says what is wrong with them.
func readTimelineQuery(q url.Values) (int, uint64, string) {
	maxResults, err := strconv.Atoi(cmp.Or(q.Get("max_results"), "10"))
	if err != nil || maxResults < 5 || maxResults > 100 {
		return 0, 0, "The 'max_results' query parameter value [" + q.Get("max_results") + "] is not between 5 and 100"
	}

	since, err := parseID(q.Get("since_id"))
	if err != nil {
		return 0, 0, "The 'since_id' query parameter is not a post ID"
	}

	return maxResults, since, ""
}

// timeline is the answer of a mentions page, with the fields q asks for.
// +checklocks:s.mu
func (s *Server) timeline(page []Post, q url.Values, more bool, next int) map[string]any {
	answer := map[string]any{}
	meta := map[string]any{"result_count": len(page)}

	if len(page) > 0 {
		meta["newest_id"], meta["oldest_id"] = page[0].ID, page[len(page)-1].ID
		answer["data"] = postsJSON(page, strings.Split(q.Get("post.fields"), ","))

		if slices.Contains(strings.Split(q.Get("expansions"), ","), "author_id") {
			answer["includes"] = map[string]any{"users": s.authorsJSON(page)}
		}
	}

	if more {
		meta["next_token"] = base32.HexEncoding.EncodeToString([]byte(strconv.Itoa(next)))
	}

	answer["meta"] = meta

	return answer
}

// postsJSON is page as X sends posts: id, text and edit history, and the
// fields asked for of author_id and created_at.
func postsJSON(page []Post, fields []string) []map[string]any {
	data := make([]map[string]any, 0, len(page))

	for _, p := range page {
		post := map[string]any{"id": p.ID, "text": p.Text, "edit_history_post_ids": []string{p.ID}}
		if slices.Contains(fields, "author_id") {
			post["author_id"] = p.AuthorID
		}

		if slices.Contains(fields, "created_at") {
			post["created_at"] = p.CreatedAt.Format("2006-01-02T15:04:05.000Z")
		}

		data = append(data, post)
	}

	return data
}

// authorsJSON is each author of page once, as X's includes.users lists
// them.
// +checklocks:s.mu
func (s *Server) authorsJSON(page []Post) []map[string]any {
	var users []map[string]any

	seen := map[string]bool{}

	for _, p := range page {
		if !seen[p.AuthorID] {
			seen[p.AuthorID] = true
			users = append(users, map[string]any{"id": p.AuthorID, "name": "Name of " + s.usernames[p.AuthorID], "username": s.usernames[p.AuthorID]})
		}
	}

	return users
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	bearer, ok := s.bearer(w, r, false)
	if !ok {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	id := s.access[bearer].userID
	writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"id": id, "name": "Name of " + s.usernames[id], "username": s.usernames[id]}})
}

func (s *Server) createPost(w http.ResponseWriter, r *http.Request) {
	bearer, ok := s.bearer(w, r, false)
	if !ok {
		return
	}

	var body struct {
		Text  string `json:"text"`
		Reply *struct {
			InReplyTo string `json:"in_reply_to_tweet_id"`
		} `json:"reply"`
	}

	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(&body); err != nil || body.Text == "" {
		problem(w, http.StatusBadRequest, "Invalid Request", "One or more parameters to your request was invalid.")

		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	inReplyTo := ""
	if body.Reply != nil {
		if !slices.ContainsFunc(s.posts, func(p Post) bool { return p.ID == body.Reply.InReplyTo }) {
			problem(w, http.StatusBadRequest, "Invalid Request", "The post you are replying to, ["+body.Reply.InReplyTo+"], does not exist")

			return
		}

		inReplyTo = body.Reply.InReplyTo
	}

	id := s.post(s.access[bearer].userID, body.Text, inReplyTo)
	writeJSON(w, http.StatusCreated, map[string]any{"data": map[string]any{"id": id, "text": body.Text, "edit_history_post_ids": []string{id}}})
}

// token is the OAuth 2.0 token endpoint of a confidential client: HTTP
// Basic authentication with the app's client ID and secret, and the
// authorization_code grant with PKCE or the refresh_token grant. A refresh
// token works once, and each refresh gives a new one, unless
// KeepRefreshTokens was called.
func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if !s.appAuth(w, r) {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	var userID, scope string

	switch r.PostFormValue("grant_type") {
	case "authorization_code":
		code := r.PostFormValue("code")
		g, ok := s.grants[code]
		delete(s.grants, code)

		if !ok || g.redirectURI != r.PostFormValue("redirect_uri") || challengeOf(r.PostFormValue("code_verifier")) != g.challenge {
			oauthError(w, http.StatusBadRequest, "invalid_request", "Value passed for the authorization code was invalid: "+code)

			return
		}

		userID, scope = g.userID, g.scope
	case "refresh_token":
		old := r.PostFormValue("refresh_token")

		var ok bool
		if userID, scope, ok = s.spendRefresh(old); !ok {
			oauthError(w, http.StatusBadRequest, "invalid_request", "Value passed for the token was invalid: "+old)

			return
		}
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "grant_type is not one this endpoint takes")

		return
	}

	access := rand.Text()
	s.access[access] = token{userID: userID, expires: time.Now().Add(accessLifetime)}
	answer := map[string]any{"token_type": "bearer", "expires_in": int(accessLifetime.Seconds()), "access_token": access, "scope": scope}

	if slices.Contains(strings.Fields(scope), "offline.access") {
		refresh := rand.Text()
		s.refresh[refresh] = userID
		answer["refresh_token"] = refresh
	}

	writeJSON(w, http.StatusOK, answer)
}

// spendRefresh returns the user and scope of refresh token t, which no
// longer works after unless KeepRefreshTokens was called; the scope then
// lacks offline.access, so the answer carries no new refresh token.
// +checklocks:s.mu
func (s *Server) spendRefresh(t string) (string, string, bool) {
	userID, ok := s.refresh[t]

	switch {
	case !ok:
		return "", "", false
	case s.keepRefresh:
		return userID, "tweet.read tweet.write users.read", true
	default:
		delete(s.refresh, t)

		return userID, "tweet.read tweet.write users.read offline.access", true
	}
}

func (s *Server) revoke(w http.ResponseWriter, r *http.Request) {
	if !s.appAuth(w, r) {
		return
	}

	t := r.PostFormValue("token")

	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.access, t)
	delete(s.refresh, t)
	s.revoked = append(s.revoked, t)
	writeJSON(w, http.StatusOK, map[string]any{"revoked": true})
}

// appAuth checks the Basic authentication of the app and answers 401 when
// it fails.
func (s *Server) appAuth(w http.ResponseWriter, r *http.Request) bool {
	id, secret, ok := r.BasicAuth()
	if !ok || id != s.ClientID || secret != s.ClientSecret {
		oauthError(w, http.StatusUnauthorized, "unauthorized_client", "Missing valid authorization header for "+id+":"+secret)

		return false
	}

	return true
}

// bearer returns the request's live Bearer token, the app's own only when
// app is set, and answers 401 when there is none.
func (s *Server) bearer(w http.ResponseWriter, r *http.Request, app bool) (string, bool) {
	t, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")

	s.mu.Lock()
	info, user := s.access[t]
	s.mu.Unlock()

	if ok && ((app && t == s.BearerToken) || (user && time.Now().Before(info.expires))) {
		return t, true
	}

	problem(w, http.StatusUnauthorized, "Unauthorized", "Unauthorized: the token "+t+" is not valid")

	return "", false
}

// pageOffset reads a pagination token, the offset of its page in a
// timeline of n posts; the empty token is the first page.
func pageOffset(token string, n int) (int, bool) {
	if token == "" {
		return 0, true
	}

	raw, err := base32.HexEncoding.DecodeString(token)
	if err != nil {
		return 0, false
	}

	offset, err := strconv.Atoi(string(raw))

	return offset, err == nil && offset >= 0 && offset <= n
}

// challengeOf is the S256 PKCE challenge of verifier (RFC 7636 4.2).
func challengeOf(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))

	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func parseID(s string) (uint64, error) {
	if s == "" {
		return 0, nil
	}

	return strconv.ParseUint(s, 10, 64)
}

// problem answers an RFC 7807 problem, as X's API does.
func problem(w http.ResponseWriter, status int, title, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"title": title, "detail": detail, "type": "about:blank", "status": status})
}

// oauthError answers an RFC 6749 5.2 error, as X's token endpoint does.
func oauthError(w http.ResponseWriter, status int, code, description string) {
	writeJSON(w, status, map[string]any{"error": code, "error_description": description})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	_ = json.NewEncoder(w).Encode(v)
}
