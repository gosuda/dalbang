package botframework_test

import (
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	fakebf "gosuda.org/dalbang/internal/fake/botframework"
	"gosuda.org/dalbang/internal/fake/pipenet"
	"gosuda.org/dalbang/internal/out/botframework"
	"gosuda.org/dalbang/internal/port"
)

// rig is one Teams app's Bot Framework on an in-memory network and a client
// of it, with an app ID, tenant and secret made for the test.
type rig struct {
	service *fakebf.Service
	client  *botframework.Client
	app     port.TeamsApp
	secret  string
}

// newRig must run inside the synctest bubble of its test.
func newRig(t *testing.T) *rig {
	t.Helper()

	r := &rig{secret: rand.Text(), app: port.TeamsApp{AppID: guid(), TenantID: guid()}}
	r.app.Secret = port.NewSecret([]byte(r.secret))

	service, err := fakebf.New(r.app.AppID, r.app.TenantID, r.secret)
	if err != nil {
		t.Fatal(err)
	}

	r.service = service
	network := pipenet.Serve(service)
	r.client = botframework.New(network.Transport())
	t.Cleanup(network.Close)

	return r
}

func guid() string {
	b := []byte(strings.ToLower(rand.Text()))

	return string(b[0:8]) + "-" + string(b[8:12]) + "-" + string(b[12:16]) + "-" + string(b[16:20]) + "-" + string(b[20:26]) + "abcdef"
}

// jwt is a token with header and claims, its signature made by sign. It is
// built here, apart from the adapter and the fake, so the tests' tokens
// owe nothing to the code they check.
func jwt(header, claims map[string]any, sign func(signed []byte) []byte) string {
	part := func(v any) string {
		data, err := json.Marshal(v)
		if err != nil {
			panic(err)
		}

		return base64.RawURLEncoding.EncodeToString(data)
	}

	signed := part(header) + "." + part(claims)

	return signed + "." + base64.RawURLEncoding.EncodeToString(sign([]byte(signed)))
}

func rs256(key *rsa.PrivateKey) func([]byte) []byte {
	return func(signed []byte) []byte {
		digest := sha256.Sum256(signed)

		sig, err := rsa.SignPKCS1v15(nil, key, crypto.SHA256, digest[:])
		if err != nil {
			panic(err)
		}

		return sig
	}
}

// goodClaims are the claims of a token Bot Framework signs for an activity
// at serviceURL to appID, issued now.
func goodClaims(appID, serviceURL string) map[string]any {
	now := time.Now().Unix()

	return map[string]any{"iss": "https://api.botframework.com", "aud": appID, "serviceurl": serviceURL, "nbf": now, "exp": now + 3600}
}

func with(claims map[string]any, key string, value any) map[string]any {
	out := maps.Clone(claims)

	if value == nil {
		delete(out, key)
	} else {
		out[key] = value
	}

	return out
}

// TestReadActivity_refusesForgedTokens: a token that fails any check of
// the authentication document is ErrUnauthenticated, whatever its body;
// one that passes them all is read.
func TestReadActivity_refusesForgedTokens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		key, kid := r.service.Key()
		header := map[string]any{"typ": "JWT", "alg": "RS256", "kid": kid}
		good := goodClaims(r.app.AppID, fakebf.ServiceURL)
		body := fakebf.Message("1485983408511", "a:17I0kl9EkpE1O9PH5TWrzrLNwnWWcfrU7Q", "Megan Bowen", "hello")

		forged := forgedTokens(t, r.app.AppID, key, kid)

		for name, authorization := range forged {
			for _, b := range [][]byte{body, []byte("not an activity")} {
				_, _, err := r.client.ReadActivity(t.Context(), r.app.AppID, authorization, b)
				if !errors.Is(err, port.ErrUnauthenticated) {
					t.Errorf("%s, body %.20q: %v, want ErrUnauthenticated", name, b, err)
				}
			}
		}

		// The serviceurl claim is compared with the activity's, so it is
		// checked once the body is read.
		emea := "Bearer " + jwt(header, with(good, "serviceurl", "https://smba.trafficmanager.net/emea/"), rs256(key))
		if _, _, err := r.client.ReadActivity(t.Context(), r.app.AppID, emea, body); !errors.Is(err, port.ErrUnauthenticated) {
			t.Errorf("another serviceurl: %v, want ErrUnauthenticated", err)
		}

		webchat := strings.Replace(string(body), `"channelId":"msteams"`, `"channelId":"webchat"`, 1)
		if _, _, err := r.client.ReadActivity(t.Context(), r.app.AppID, "Bearer "+jwt(header, good, rs256(key)), []byte(webchat)); !errors.Is(err, port.ErrUnauthenticated) {
			t.Errorf("an activity of a channel the key does not endorse: %v, want ErrUnauthenticated", err)
		}

		// Within the five minutes of skew the document allows, a token holds.
		now := time.Now().Unix()
		for name, claims := range map[string]map[string]any{"good": good, "expired 4 minutes ago": with(good, "exp", now-4*60), "audience list": with(good, "aud", []string{"x", r.app.AppID})} {
			if _, ok, err := r.client.ReadActivity(t.Context(), r.app.AppID, "Bearer "+jwt(header, claims, rs256(key)), body); err != nil || !ok {
				t.Errorf("%s: ok %v, %v; want the message", name, ok, err)
			}
		}
	})
}

// forgedTokens are Authorization values that each fail one check of the
// authentication document for appID, whose Bot Framework signs with key.
func forgedTokens(t *testing.T, appID string, key *rsa.PrivateKey, kid string) map[string]string {
	t.Helper()

	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	header := map[string]any{"typ": "JWT", "alg": "RS256", "kid": kid}
	good := goodClaims(appID, fakebf.ServiceURL)
	now := time.Now().Unix()

	return map[string]string{
		"another key":         "Bearer " + jwt(header, good, rs256(other)),
		"an unknown key ID":   "Bearer " + jwt(with(header, "kid", rand.Text()), good, rs256(key)),
		"another audience":    "Bearer " + jwt(header, with(good, "aud", guid()), rs256(key)),
		"no audience of ours": "Bearer " + jwt(header, with(good, "aud", []string{guid(), "https://api.botframework.com"}), rs256(key)),
		"another issuer":      "Bearer " + jwt(header, with(good, "iss", "https://sts.windows.net/d6d49420-f39b-4df7-a1dc-d59a935871db/"), rs256(key)),
		"expired":             "Bearer " + jwt(header, with(good, "exp", now-6*60), rs256(key)),
		"no expiry":           "Bearer " + jwt(header, with(good, "exp", nil), rs256(key)),
		"not valid yet":       "Bearer " + jwt(header, with(good, "nbf", now+6*60), rs256(key)),
		"no serviceurl":       "Bearer " + jwt(header, with(good, "serviceurl", nil), rs256(key)),
		"alg none":            "Bearer " + jwt(with(header, "alg", "none"), good, func([]byte) []byte { return nil }),
		"HS256 with the public key": "Bearer " + jwt(with(header, "alg", "HS256"), good, func(signed []byte) []byte {
			mac := hmac.New(sha256.New, key.PublicKey.N.Bytes())
			mac.Write(signed)

			return mac.Sum(nil)
		}),
		"RS512 named, RS256 signed": "Bearer " + jwt(with(header, "alg", "RS512"), good, rs256(key)),
		"no Bearer scheme":          jwt(header, good, rs256(key)),
		"not a JWT":                 "Bearer " + rand.Text(),
	}
}

// TestReadActivity_recordedActivities: every recorded message activity
// becomes an inbound message that passes ChannelMessage.Check and is
// answered at its own serviceUrl; every other activity carries none.
func TestReadActivity_recordedActivities(t *testing.T) {
	want := map[string]port.ChannelInbound{
		"message_personal.json": {
			ExternalID: "1485983408511", From: "Megan Bowen", Text: "Hello Teams TestAgent.Sending bold-italic rich text",
			ReplyTo: port.ChannelAddress{
				Conversation: "a:17I0kl9EkpE1O9PH5TWrzrLNwnWWcfrU7QZjKR0WSfOpzbfcAg2IaydGElSo10tVr4C7Fc6GtieTJX663WuJCc1uA83n4CSrHSgGBj5XNYLcVlJAs2ZX8DbYBPck201w-",
				Thread:       "1485983408511", ServiceURL: "https://smba.trafficmanager.net/amer/",
			},
		},
		"message_channel_mention.json": {
			ExternalID: "1481567603816", From: "Jane Smith", Text: "Hey <at>Pranav Smith</at> check out this message",
			ReplyTo: port.ChannelAddress{
				Conversation: "19:aebd0ad4d6ab42c8b9ed19c251c2fc37@thread.skype;messageid=1481567603816",
				Thread:       "1481567603816", ServiceURL: "https://skype.botframework.com",
			},
		},
		"event_read_receipt.json": {},
		"message_update.json":     {},
	}

	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)

		for name, want := range want {
			body, err := os.ReadFile(filepath.Join("testdata", name))
			if err != nil {
				t.Fatal(err)
			}

			var a struct {
				ServiceURL string `json:"serviceUrl"`
			}
			if err := json.Unmarshal(body, &a); err != nil {
				t.Fatal(err)
			}

			in, ok, err := r.client.ReadActivity(t.Context(), r.app.AppID, "Bearer "+r.service.Token(a.ServiceURL), body)
			if err != nil || ok != (want.ExternalID != "") {
				t.Errorf("%s: ok %v, %v", name, ok, err)

				continue
			}

			if !ok {
				continue
			}

			if err := (port.ChannelMessage{ChannelInbound: in}).Check(port.ChannelTeams); err != nil {
				t.Errorf("%s: %v", name, err)
			}

			in.ReceivedAt = time.Time{}
			if in != want {
				t.Errorf("%s: %+v, want %+v", name, in, want)
			}
		}
	})
}

// TestReadActivity_badBody: with a good token, a body that is not an
// activity, or a message without what a reply needs, is invalid.
func TestReadActivity_badBody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		authorization := "Bearer " + r.service.Token(fakebf.ServiceURL)

		for _, body := range []string{
			"not json",
			`{"text":"no type"}`,
			`{"type":"message","serviceUrl":"https://smba.trafficmanager.net/amer/","channelId":"msteams","from":{"id":"29:1"},"conversation":{"id":"a:1"}}`,
			`{"type":"message","id":"1 2","serviceUrl":"https://smba.trafficmanager.net/amer/","channelId":"msteams","from":{"id":"29:1"},"conversation":{"id":"a:1"}}`,
		} {
			_, _, err := r.client.ReadActivity(t.Context(), r.app.AppID, authorization, []byte(body))
			if _, ok := errors.AsType[*port.InvalidError](err); !ok {
				t.Errorf("%s: %v, want an *InvalidError", body, err)
			}
		}
	})
}

// TestReadActivity_keySetRefresh: the key set is read once, again for a key
// it lacks at most once in five minutes, and again once it is a day old.
func TestReadActivity_keySetRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		body := fakebf.Message("1", "a:1", "Ann", "hi")
		read := func() error {
			_, _, err := r.client.ReadActivity(t.Context(), r.app.AppID, "Bearer "+r.service.Token(fakebf.ServiceURL), body)

			return err
		}
		fetches := func(want int) {
			t.Helper()

			if got := r.service.KeyFetches(); got != want {
				t.Fatalf("the key set was read %d times, want %d", got, want)
			}
		}

		if err := read(); err != nil {
			t.Fatal(err)
		}

		fetches(1)

		if err := r.service.RotateKey(); err != nil {
			t.Fatal(err)
		}

		for range 50 {
			if err := read(); !errors.Is(err, port.ErrUnauthenticated) {
				t.Fatalf("a new key within five minutes of the last read: %v", err)
			}
		}

		fetches(1)
		time.Sleep(5 * time.Minute)

		if err := read(); err != nil {
			t.Fatalf("a new key five minutes on: %v", err)
		}

		fetches(2)
		time.Sleep(24*time.Hour - time.Second)

		if err := read(); err != nil {
			t.Fatal(err)
		}

		fetches(2)
		time.Sleep(time.Second)

		if err := read(); err != nil {
			t.Fatal(err)
		}

		fetches(3)
	})
}

// TestReadActivity_keySetOutage: with no key set read, an outage of Bot
// Framework's metadata is ErrUnavailable and is tried again at most once
// in five minutes; once a set was read, a failed daily refresh keeps it.
func TestReadActivity_keySetOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, err := fakebf.New(guid(), guid(), rand.Text())
		if err != nil {
			t.Fatal(err)
		}

		var down atomic.Bool

		var tries atomic.Int32

		network := pipenet.Serve(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Host == "login.botframework.com" && down.Load() {
				tries.Add(1)
				http.Error(w, "unavailable", http.StatusServiceUnavailable)

				return
			}

			service.ServeHTTP(w, req)
		}))
		defer network.Close()

		client := botframework.New(network.Transport())
		appID := audienceOf(t, service.Token(fakebf.ServiceURL))
		read := func() error {
			_, _, err := client.ReadActivity(t.Context(), appID, "Bearer "+service.Token(fakebf.ServiceURL), fakebf.Message("1", "a:1", "Ann", "hi"))

			return err
		}

		down.Store(true)

		for range 3 {
			if err := read(); !errors.Is(err, port.ErrUnavailable) {
				t.Fatalf("with the metadata down: %v, want ErrUnavailable", err)
			}
		}

		if got := tries.Load(); got != 1 {
			t.Fatalf("the metadata was tried %d times within five minutes, want 1", got)
		}

		time.Sleep(5 * time.Minute)
		down.Store(false)

		if err := read(); err != nil {
			t.Fatalf("with the metadata back: %v", err)
		}

		time.Sleep(25 * time.Hour)
		down.Store(true)

		if err := read(); err != nil {
			t.Fatalf("a failed daily refresh refused a known key: %v", err)
		}
	})
}

// audienceOf returns the aud claim of token.
func audienceOf(t *testing.T, token string) string {
	t.Helper()

	data, err := base64.RawURLEncoding.DecodeString(strings.Split(token, ".")[1])
	if err != nil {
		t.Fatal(err)
	}

	var c struct {
		Aud string `json:"aud"`
	}
	if err := json.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}

	return c.Aud
}

// TestReadActivity_cleansText: a sender and text with control characters
// and past the caps arrive as one line and text, cleaned and whole, for the
// server to mask before it cuts them.
func TestReadActivity_cleansText(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		text := "first\r\nsecond\x00" + strings.Repeat("x", port.MaxChannelTextRunes)
		body := fakebf.Message("1", "a:1", "Ann\nBob\x1b"+strings.Repeat("y", port.MaxChannelSenderRunes), text)

		in, ok, err := r.client.ReadActivity(t.Context(), r.app.AppID, "Bearer "+r.service.Token(fakebf.ServiceURL), body)
		if err != nil || !ok {
			t.Fatalf("ok %v, %v", ok, err)
		}

		if err := in.Check(port.ChannelTeams); err != nil {
			t.Fatal(err)
		}

		from, text := "Ann Bob "+strings.Repeat("y", port.MaxChannelSenderRunes), "first\nsecond "+strings.Repeat("x", port.MaxChannelTextRunes)
		if string(in.From) != from || string(in.Text) != text {
			t.Fatalf("from %.20q, text %.20q, want %.20q and %.20q whole", in.From, in.Text, from, text)
		}
	})
}

// TestReadActivity_recordedKeySet: Bot Framework's own metadata and key set
// parse: a token naming one of its keys fails on its signature, not on the
// set.
func TestReadActivity_recordedKeySet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		recorded := map[string]string{
			"/v1/.well-known/openidconfiguration": "openidconfiguration.json",
			"/v1/.well-known/keys":                "keys.json",
		}
		network := pipenet.Serve(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			name, ok := recorded[req.URL.Path]
			if req.Host != "login.botframework.com" || !ok {
				http.NotFound(w, req)

				return
			}

			http.ServeFile(w, req, filepath.Join("testdata", name))
		}))
		defer network.Close()

		client := botframework.New(network.Transport())
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}

		appID := guid()
		token := jwt(map[string]any{"alg": "RS256", "kid": "I8WJahXrrRCH26DrPGgQotYQsIM"}, goodClaims(appID, fakebf.ServiceURL), rs256(key))

		_, _, err = client.ReadActivity(t.Context(), appID, "Bearer "+token, fakebf.Message("1", "a:1", "Ann", "hi"))
		if !errors.Is(err, port.ErrUnauthenticated) || !strings.Contains(err.Error(), "signature") {
			t.Fatalf("a token of a recorded key with a wrong signature: %v, want ErrUnauthenticated for its signature", err)
		}
	})
}

// TestSendTeams_replies: a reply goes to the Connector at the activity's
// serviceUrl, with or without its final slash, as a reply to its thread,
// with the IDs escaped as path segments.
func TestSendTeams_replies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		conversation := "19:aebd0ad4d6ab42c8b9ed19c251c2fc37@thread.skype;messageid=1481567603816"

		for _, to := range []port.ChannelAddress{
			{Conversation: conversation, Thread: "1481567603816", ServiceURL: "https://smba.trafficmanager.net/amer/"},
			{Conversation: "a:1", Thread: "f:2", ServiceURL: "https://smba.trafficmanager.net/amer"},
			{Conversation: "a:1", ServiceURL: "https://smba.trafficmanager.net/amer/"},
		} {
			if err := r.client.SendTeams(t.Context(), r.app, to, "line one\nline two"); err != nil {
				t.Fatalf("SendTeams to %+v: %v", to, err)
			}
		}

		want := []fakebf.Reply{
			{Path: "/amer/v3/conversations/19:aebd0ad4d6ab42c8b9ed19c251c2fc37@thread.skype%3Bmessageid=1481567603816/activities/1481567603816", Type: "message", Text: "line one\nline two", ReplyToID: "1481567603816"},
			{Path: "/amer/v3/conversations/a:1/activities/f:2", Type: "message", Text: "line one\nline two", ReplyToID: "f:2"},
			{Path: "/amer/v3/conversations/a:1/activities", Type: "message", Text: "line one\nline two"},
		}
		if got := r.service.Replies(); !slices.Equal(got, want) {
			t.Fatalf("replies = %+v\nwant %+v", got, want)
		}

		if err := r.client.SendTeams(t.Context(), r.app, port.ChannelAddress{Conversation: "a:1", ServiceURL: "http://smba.trafficmanager.net/amer/"}, "hi"); err == nil {
			t.Fatal("SendTeams sent to a serviceUrl that is not https")
		}
	})
}

// TestTeams_refusedSecret: a secret or tenant Entra refuses fails with
// ErrChannelCredentials, and no error quotes the secret, though Entra's
// answer does. The secret goes only to Entra, and the Connector token only
// to the Connector.
func TestTeams_refusedSecret(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		wrong := rand.Text()
		to := port.ChannelAddress{Conversation: "a:1", Thread: "1", ServiceURL: fakebf.ServiceURL}
		badSecret := port.TeamsApp{AppID: r.app.AppID, TenantID: r.app.TenantID, Secret: port.NewSecret([]byte(wrong))}
		badTenant := port.TeamsApp{AppID: r.app.AppID, TenantID: guid(), Secret: r.app.Secret}

		errs := map[string]error{
			"CheckTeams, secret": r.client.CheckTeams(t.Context(), badSecret),
			"CheckTeams, tenant": r.client.CheckTeams(t.Context(), badTenant),
			"SendTeams":          r.client.SendTeams(t.Context(), badSecret, to, "hi"),
		}

		checkRefused(t, errs, wrong, r.secret)

		if err := r.client.SendTeams(t.Context(), r.app, to, "hi"); err != nil {
			t.Fatal(err)
		}

		for _, req := range r.service.Requests() {
			if (req.ClientSecret != "" && req.Host != "login.microsoftonline.com") || (req.Authorization != "" && req.Host != "smba.trafficmanager.net") {
				t.Errorf("a secret or token went to %s%s", req.Host, req.Path)
			}
		}
	})
}

// checkRefused checks that each of errs refuses credentials and quotes none
// of secrets.
func checkRefused(t *testing.T, errs map[string]error, secrets ...string) {
	t.Helper()

	for name, err := range errs {
		if !errors.Is(err, port.ErrChannelCredentials) {
			t.Errorf("%s: %v, want ErrChannelCredentials", name, err)

			continue
		}

		for _, secret := range secrets {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: the error %q quotes a secret", name, err)
			}
		}
	}
}
