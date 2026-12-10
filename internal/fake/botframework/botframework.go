// Package botframework is Bot Framework, Microsoft Entra and a Bot
// Connector service, in process, in the wire format of their documents:
// the OpenID metadata and key set at login.botframework.com, the
// client-credentials token endpoint at login.microsoftonline.com, and the
// Connector's reply endpoint at smba.trafficmanager.net, which records
// what it gets. Serve it with pipenet, whose transport keeps the host names
// it routes by.
//
// Its signing key is made when it starts, and Token signs with it, so a
// test can post activities as Bot Framework does.
package botframework

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ServiceURL is the Connector service the activities of this fake name.
const ServiceURL = "https://smba.trafficmanager.net/amer/"

// Request is one request the service got, as it came.
type Request struct {
	Host          string
	Path          string
	Authorization string
	// ClientSecret is the client_secret of a token request.
	ClientSecret string
}

// Reply is one activity the Connector service got.
type Reply struct {
	// Path is the request's path, with the conversation and the activity
	// replied to escaped as they came.
	Path      string
	Type      string
	Text      string
	ReplyToID string
}

// Service is Bot Framework for one app registration of one tenant.
type Service struct {
	appID, tenantID, secret string

	mu sync.Mutex
	// endorsements are the channels the signing key endorses.
	// +checklocks:mu
	endorsements []string
	// +checklocks:mu
	key *rsa.PrivateKey
	// +checklocks:mu
	kid string
	// +checklocks:mu
	keyFetches int
	// +checklocks:mu
	requests []Request
	// +checklocks:mu
	replies []Reply
	// +checklocks:mu
	issued map[string]bool
}

// New returns Bot Framework for the app appID of tenant tenantID, whose
// client secret is secret, with a fresh signing key that endorses msteams.
func New(appID, tenantID, secret string) (*Service, error) {
	s := &Service{appID: appID, tenantID: tenantID, secret: secret, endorsements: []string{"msteams"}, issued: map[string]bool{}}
	if err := s.RotateKey(); err != nil {
		return nil, err
	}

	return s, nil
}

// RotateKey replaces the signing key with a fresh one under a new ID, as
// Bot Framework adds keys to its set.
func (s *Service) RotateKey() error {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return fmt.Errorf("make a signing key: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.key, s.kid = key, rand.Text()

	return nil
}

// Endorse sets the channels the signing key endorses.
func (s *Service) Endorse(channels ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.endorsements = append([]string(nil), channels...)
}

// Key returns the signing key and its ID, for a test that signs its own
// tokens.
func (s *Service) Key() (*rsa.PrivateKey, string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.key, s.kid
}

// Token returns a token Bot Framework signs for an activity at serviceURL
// to the app: issuer, audience, serviceurl and an hour's lifetime from now.
func (s *Service) Token(serviceURL string) string {
	now := time.Now().Unix()
	key, kid := s.Key()

	return Sign(key, kid, map[string]any{
		"iss": "https://api.botframework.com", "aud": s.appID, "serviceurl": serviceURL,
		"nbf": now, "exp": now + 3600,
	})
}

// Sign returns a JWT of claims signed with RS256 by key, whose ID is kid.
func Sign(key *rsa.PrivateKey, kid string, claims map[string]any) string {
	signed := part(map[string]any{"typ": "JWT", "alg": "RS256", "x5t": kid, "kid": kid}) + "." + part(claims)
	digest := sha256.Sum256([]byte(signed))

	sig, err := rsa.SignPKCS1v15(nil, key, crypto.SHA256, digest[:])
	if err != nil {
		panic(fmt.Sprintf("sign with a key of the fake: %v", err))
	}

	return signed + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func part(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("encode a token part: %v", err))
	}

	return base64.RawURLEncoding.EncodeToString(data)
}

// Message returns a Teams message activity of a personal chat, in the
// form of Teams' "Conversation messages" document, at ServiceURL.
func Message(id, conversation, fromName, text string) []byte {
	data, err := json.Marshal(map[string]any{
		"type": "message", "id": id, "timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"serviceUrl": ServiceURL, "channelId": "msteams",
		"from":         map[string]any{"id": "29:1XJKJMvc5GBtc2JwZq0oj8tHZmzrQgFmB39ATiQWA85gQtHieVkKilBZ9XHoq9j7Zaqt7CZ-NJWi7me2kHTL3Bw", "name": fromName},
		"conversation": map[string]any{"conversationType": "personal", "id": conversation},
		"recipient":    map[string]any{"id": "28:c9e8c047-2a74-40a2-b28a-b162d5f5327c", "name": "Teams TestAgent"},
		"textFormat":   "plain", "text": text, "locale": "en-US",
	})
	if err != nil {
		panic(fmt.Sprintf("encode an activity: %v", err))
	}

	return data
}

// KeyFetches returns how many times the key set was read.
func (s *Service) KeyFetches() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.keyFetches
}

// Requests returns every request so far.
func (s *Service) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]Request(nil), s.requests...)
}

// Replies returns the activities the Connector service got so far.
func (s *Service) Replies() []Reply {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]Reply(nil), s.replies...)
}

// ServeHTTP serves the three hosts.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	form, _ := url.ParseQuery(string(body))

	s.mu.Lock()
	s.requests = append(s.requests, Request{Host: r.Host, Path: r.URL.Path, Authorization: r.Header.Get("Authorization"), ClientSecret: form.Get("client_secret")})
	s.mu.Unlock()

	switch {
	case r.Host == "login.botframework.com" && r.URL.Path == "/v1/.well-known/openidconfiguration":
		writeJSON(w, http.StatusOK, map[string]any{
			"issuer": "https://api.botframework.com", "authorization_endpoint": "https://invalid.botframework.com",
			"jwks_uri": "https://login.botframework.com/v1/.well-known/keys", "id_token_signing_alg_values_supported": []string{"RS256"},
			"token_endpoint_auth_methods_supported": []string{"private_key_jwt"},
		})
	case r.Host == "login.botframework.com" && r.URL.Path == "/v1/.well-known/keys":
		writeJSON(w, http.StatusOK, s.keySet())
	case r.Host == "login.microsoftonline.com" && r.Method == http.MethodPost:
		s.grant(w, r.URL.Path, form)
	case r.Host == "smba.trafficmanager.net" && r.Method == http.MethodPost:
		s.reply(w, r, body)
	default:
		http.NotFound(w, r)
	}
}

func (s *Service) keySet() any {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.keyFetches++
	public := s.key.PublicKey

	return map[string]any{"keys": []map[string]any{{
		"kty": "RSA", "use": "sig", "kid": s.kid, "x5t": s.kid,
		"n":            base64.RawURLEncoding.EncodeToString(public.N.Bytes()),
		"e":            base64.RawURLEncoding.EncodeToString(big.NewInt(int64(public.E)).Bytes()),
		"endorsements": s.endorsements,
	}}}
}

// grant answers a client-credentials request as Entra does. A refusal
// quotes what it got, so a client that quotes answers shows in its errors.
func (s *Service) grant(w http.ResponseWriter, path string, form url.Values) {
	switch {
	case path != "/"+s.tenantID+"/oauth2/v2.0/token":
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request", "error_description": "AADSTS90002: Tenant '" + path + "' not found.", "error_codes": []int{90002}})
	case form.Get("grant_type") != "client_credentials" || form.Get("scope") != "https://api.botframework.com/.default":
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_scope", "error_description": "AADSTS70011: The provided value for the input parameter 'scope' is not valid.", "error_codes": []int{70011}})
	case form.Get("client_id") != s.appID || form.Get("client_secret") != s.secret:
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_client", "error_description": "AADSTS7000215: Invalid client secret provided: " + form.Get("client_secret"), "error_codes": []int{7000215}})
	default:
		token := rand.Text()

		s.mu.Lock()
		s.issued[token] = true
		s.mu.Unlock()

		writeJSON(w, http.StatusOK, map[string]any{"token_type": "Bearer", "expires_in": 3599, "ext_expires_in": 3599, "access_token": token})
	}
}

// reply takes an activity the bot posts to a conversation.
func (s *Service) reply(w http.ResponseWriter, r *http.Request, body []byte) {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")

	s.mu.Lock()
	ok := s.issued[token]
	s.mu.Unlock()

	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"message": "Authorization has been denied for this request: " + token})

		return
	}

	var a struct {
		Type      string `json:"type"`
		Text      string `json:"text"`
		ReplyToID string `json:"replyToId"`
	}
	if !strings.HasPrefix(r.URL.Path, "/amer/v3/conversations/") || json.Unmarshal(body, &a) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]any{"code": "BadArgument", "message": "Malformed activity"}})

		return
	}

	s.mu.Lock()
	s.replies = append(s.replies, Reply{Path: r.URL.EscapedPath(), Type: a.Type, Text: a.Text, ReplyToID: a.ReplyToID})
	n := len(s.replies)
	s.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{"id": fmt.Sprintf("1%012d", n)})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
