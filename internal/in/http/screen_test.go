package http_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"log/slog"
	nethttp "net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"gosuda.org/dalbang/internal/in/http"
	"gosuda.org/dalbang/internal/port"
)

// The live view's wire contract, as viewScreen documents it for clients.
const (
	screenURL        = "ws://dalbang.test/v1/computer/screen"
	authTimeout      = 5 * time.Second
	pingInterval     = 15 * time.Second
	pongTimeout      = 10 * time.Second
	writeTimeout     = 10 * time.Second
	maxMessageBytes  = 64 << 10
	pointerBurst     = 250
	otherBurst       = 100
	tileHeaderLength = 9
)

func originHeader(origins ...string) nethttp.Header {
	return nethttp.Header{"Origin": origins}
}

func dialScreen(t *testing.T, client *nethttp.Client, header nethttp.Header) *websocket.Conn {
	t.Helper()

	conn, resp, err := websocket.Dial(t.Context(), screenURL, &websocket.DialOptions{HTTPClient: client, HTTPHeader: header})
	if err != nil {
		t.Fatalf("dial the live view: %v (answer %+v)", err, resp)
	}

	return conn
}

// startScreen serves the live view of f and c and dials it from the public
// origin. Call it inside a synctest bubble; the returned function closes the
// socket and stops the server.
func startScreen(t *testing.T, f *fakeApp, c *fakeComputer, logger *slog.Logger) (*websocket.Conn, func()) {
	t.Helper()

	client, stop := serveOnPipes(newComputerHandler(t, f, c, logger))
	conn := dialScreen(t, client, originHeader(publicOrigin))

	return conn, func() {
		_ = conn.CloseNow()

		synctest.Wait()
		stop()
	}
}

func sendText(t *testing.T, conn *websocket.Conn, text string) {
	t.Helper()

	if err := conn.Write(t.Context(), websocket.MessageText, []byte(text)); err != nil {
		t.Fatalf("send %.80s: %v", text, err)
	}
}

func sendJSON(t *testing.T, conn *websocket.Conn, fields map[string]any) {
	t.Helper()
	sendText(t, conn, jsonObject(t, fields))
}

func sendAuth(t *testing.T, conn *websocket.Conn, token string) {
	t.Helper()
	sendJSON(t, conn, map[string]any{"type": "auth", "access_token": token})
}

// readFrame reads the next frame. A frame that never comes fails the test
// once the bubble's clock passes an hour, which it does at once when nothing
// else can happen.
func readFrame(t *testing.T, conn *websocket.Conn) (websocket.MessageType, []byte) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()

	typ, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read a frame: %v", err)
	}

	return typ, data
}

func readJSONFrame(t *testing.T, conn *websocket.Conn) map[string]any {
	t.Helper()

	typ, data := readFrame(t, conn)
	if typ != websocket.MessageText {
		t.Fatalf("got a %v frame, want a JSON text frame", typ)
	}

	var frame map[string]any
	if err := json.Unmarshal(data, &frame); err != nil {
		t.Fatalf("text frame %q is not a JSON object: %v", data, err)
	}

	return frame
}

// closeStatus reads until the server closes the socket and returns the
// status of its close frame, -1 when it closed without one.
func closeStatus(conn *websocket.Conn) (websocket.StatusCode, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()

	_, data, err := conn.Read(ctx)

	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return 0, errors.New("the server never closed the socket")
	case err != nil:
		return websocket.CloseStatus(err), nil
	default:
		return 0, fmt.Errorf("got frame %q, want the socket closed", data)
	}
}

func wantClose(t *testing.T, conn *websocket.Conn, want websocket.StatusCode) {
	t.Helper()

	got, err := closeStatus(conn)
	if err != nil {
		t.Fatal(err)
	}

	if got != want {
		t.Errorf("close status = %v, want %v", got, want)
	}
}

// errorWant is what an error frame must say; empty fields must be absent.
type errorWant struct {
	replyTo, code, field string
}

// wantError reads an error frame and checks it against want.
func wantError(t *testing.T, conn *websocket.Conn, want errorWant) {
	t.Helper()

	frame := readJSONFrame(t, conn)

	if id, _ := frame["request_id"].(string); len(id) < 20 {
		t.Errorf("error frame %v has no request ID", frame)
	}

	delete(frame, "request_id")
	delete(frame, "message")

	wantFrame := map[string]any{"type": "error", "code": want.code}
	if want.replyTo != "" {
		wantFrame["reply_to"] = want.replyTo
	}

	if want.field != "" {
		wantFrame["field"] = want.field
	}

	if !reflect.DeepEqual(frame, wantFrame) {
		t.Errorf("error frame = %v, want %v", frame, wantFrame)
	}
}

// useCases drops the WatchScreen call, which runs beside the socket's
// messages and so lands among their calls in no fixed order.
func useCases(calls []any) []any {
	var uses []any

	for _, call := range calls {
		if _, ok := call.(watchCall); !ok {
			uses = append(uses, call)
		}
	}

	return uses
}

// decodeTile reads a binary frame as viewScreen lays a tile out.
func decodeTile(t *testing.T, frame []byte) port.Tile {
	t.Helper()

	if len(frame) < tileHeaderLength {
		t.Fatalf("tile frame of %d bytes is shorter than its header", len(frame))
	}

	field := func(at int) int { return int(frame[at])<<8 | int(frame[at+1]) }
	x, y, w, h := field(1), field(3), field(5), field(7)
	codecs := map[byte]port.TileCodec{1: port.TilePNG, 2: port.TileJPEG}

	return port.Tile{Rect: image.Rect(x, y, x+w, y+h), Codec: codecs[frame[0]], Data: frame[tileHeaderLength:]}
}

func TestNew_screenSession(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := newFakeApp()
		c := newFakeComputer()
		tile := port.Tile{Rect: image.Rect(64, 32, 128, 48), Codec: port.TilePNG, Data: []byte("\x89PNG tile")}
		c.views = []port.ScreenView{port.ScreenResize{Width: 1280, Height: 800}, tile}

		conn, stop := startScreen(t, f, c, discardLogs())
		defer stop()

		sendAuth(t, conn, f.accessToken)

		if got, want := readJSONFrame(t, conn), map[string]any{"type": "resize", "width": 1280.0, "height": 800.0}; !reflect.DeepEqual(got, want) {
			t.Errorf("first frame = %v, want %v", got, want)
		}

		if typ, frame := readFrame(t, conn); typ != websocket.MessageBinary || !reflect.DeepEqual(decodeTile(t, frame), tile) {
			t.Errorf("tile frame = %v %q, want %+v", typ, frame, tile)
		}

		held := map[string]any{"type": "lease", "held": true, "expires_at": "2026-12-01T10:00:15Z"}

		sendJSON(t, conn, map[string]any{"type": "acquire"})

		if got := readJSONFrame(t, conn); !reflect.DeepEqual(got, held) {
			t.Errorf("acquire answered %v, want %v", got, held)
		}

		sendJSON(t, conn, map[string]any{"type": "key", "keysym": 0xff1b, "down": true})
		sendJSON(t, conn, map[string]any{"type": "pointer", "x": 640, "y": 400, "buttons": 1})
		sendJSON(t, conn, map[string]any{"type": "text", "text": "안녕하세요"})
		sendJSON(t, conn, map[string]any{"type": "renew"})

		if got := readJSONFrame(t, conn); !reflect.DeepEqual(got, held) {
			t.Errorf("renew answered %v, want %v", got, held)
		}

		sendJSON(t, conn, map[string]any{"type": "release"})

		if got, want := readJSONFrame(t, conn), map[string]any{"type": "lease", "held": false}; !reflect.DeepEqual(got, want) {
			t.Errorf("release answered %v, want %v", got, want)
		}

		if err := conn.Close(websocket.StatusNormalClosure, ""); err != nil {
			t.Fatalf("close: %v", err)
		}

		synctest.Wait()

		p := f.principal
		want := []any{
			watchCall{p: p},
			acquireCall{p: p},
			inputCall{p: p, lease: "lease-1", in: port.KeyInput{Keysym: 0xff1b, Down: true}},
			inputCall{p: p, lease: "lease-1", in: port.PointerInput{Buttons: 1, X: 640, Y: 400}},
			inputCall{p: p, lease: "lease-1", in: port.TextInput{Text: "안녕하세요"}},
			renewCall{p: p, lease: "lease-1"},
			releaseCall{p: p, lease: "lease-1"},
		}

		if calls := c.recorded(); !reflect.DeepEqual(calls, want) {
			t.Errorf("calls = %+v\nwant %+v", calls, want)
		}
	})
}

func TestNew_screenTileFrames(t *testing.T) {
	t.Parallel()

	fits := []port.Tile{
		{Rect: image.Rect(0, 0, 1, 1), Codec: port.TilePNG, Data: []byte("p")},
		{Rect: image.Rect(0, 0, 65535, 65535), Codec: port.TileJPEG, Data: []byte("whole")},
		{Rect: image.Rect(65535, 65535, 65536, 65536), Codec: port.TileJPEG, Data: []byte("corner")},
		{Rect: image.Rect(300, 200, 364, 264), Codec: port.TilePNG},
	}

	for _, tile := range fits {
		t.Run(fmt.Sprintf("%s at %v", tile.Codec, tile.Rect), func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				f := newFakeApp()
				c := newFakeComputer()
				c.views = []port.ScreenView{tile}

				conn, stop := startScreen(t, f, c, discardLogs())
				defer stop()

				sendAuth(t, conn, f.accessToken)

				typ, frame := readFrame(t, conn)
				if typ != websocket.MessageBinary {
					t.Fatalf("got a %v frame, want binary", typ)
				}

				got := decodeTile(t, frame)
				if !got.Rect.Eq(tile.Rect) || got.Codec != tile.Codec || !bytes.Equal(got.Data, tile.Data) {
					t.Errorf("tile came back as %+v, want %+v", got, tile)
				}
			})
		})
	}

	misfits := []port.Tile{
		{Rect: image.Rect(65536, 0, 65537, 1), Codec: port.TilePNG},
		{Rect: image.Rect(0, 65536, 1, 65537), Codec: port.TilePNG},
		{Rect: image.Rect(0, 0, 65536, 1), Codec: port.TilePNG},
		{Rect: image.Rect(0, 0, 1, 65536), Codec: port.TilePNG},
		{Rect: image.Rect(-1, 0, 1, 1), Codec: port.TilePNG},
		{Rect: image.Rect(5, 5, 5, 9), Codec: port.TilePNG},
		{Rect: image.Rect(0, 0, 8, 8), Codec: "webp"},
	}

	for _, tile := range misfits {
		t.Run(fmt.Sprintf("refuses %q at %v", tile.Codec, tile.Rect), func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				f := newFakeApp()
				c := newFakeComputer()
				c.views = []port.ScreenView{tile}

				conn, stop := startScreen(t, f, c, discardLogs())
				defer stop()

				sendAuth(t, conn, f.accessToken)
				wantError(t, conn, errorWant{code: "internal"})
				wantClose(t, conn, websocket.StatusInternalError)
			})
		})
	}
}

func TestNew_screenAuthDeadline(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		query func(f *fakeApp) string
	}{
		{"silent socket", func(*fakeApp) string { return "" }},
		{"token in the URL", func(f *fakeApp) string { return "?access_token=" + f.accessToken }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				f := newFakeApp()
				c := newFakeComputer()

				client, stop := serveOnPipes(newComputerHandler(t, f, c, discardLogs()))
				defer stop()

				conn, _, err := websocket.Dial(t.Context(), screenURL+tc.query(f), &websocket.DialOptions{HTTPClient: client})
				if err != nil {
					t.Fatalf("dial: %v", err)
				}
				defer func() { _ = conn.CloseNow() }()

				closed := make(chan websocket.StatusCode, 1)

				var reader sync.WaitGroup
				defer reader.Wait()

				reader.Go(func() {
					status, _ := closeStatus(conn)
					closed <- status
				})

				time.Sleep(authTimeout - time.Nanosecond)
				synctest.Wait()

				select {
				case status := <-closed:
					t.Fatalf("the socket closed (%v) before the %v deadline", status, authTimeout)
				default:
				}

				time.Sleep(time.Nanosecond)
				synctest.Wait()

				select {
				case status := <-closed:
					if status != -1 {
						t.Errorf("close status = %v, want a close without a frame", status)
					}
				default:
					t.Fatalf("the socket is open %v after the upgrade", authTimeout)
				}

				if calls := c.recorded(); len(calls) != 0 {
					t.Errorf("calls = %+v, want none from an unauthenticated socket", calls)
				}
			})
		})
	}
}

func TestNew_screenAuthRefusals(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		authErr    error
		send       func(t *testing.T, conn *websocket.Conn, f *fakeApp)
		wantCode   string
		wantField  string
		wantStatus websocket.StatusCode
	}{
		{
			name:     "wrong token",
			send:     func(t *testing.T, conn *websocket.Conn, _ *fakeApp) { sendAuth(t, conn, rand.Text()) },
			wantCode: "unauthenticated", wantStatus: websocket.StatusPolicyViolation,
		},
		{
			name:     "empty token",
			send:     func(t *testing.T, conn *websocket.Conn, _ *fakeApp) { sendAuth(t, conn, "") },
			wantCode: "unauthenticated", wantStatus: websocket.StatusPolicyViolation,
		},
		{
			name:     "expired token",
			authErr:  port.ErrExpired,
			send:     func(t *testing.T, conn *websocket.Conn, f *fakeApp) { sendAuth(t, conn, f.accessToken) },
			wantCode: "expired", wantStatus: websocket.StatusPolicyViolation,
		},
		{
			name:     "storage down",
			authErr:  fmt.Errorf("look up session: %w", port.ErrUnavailable),
			send:     func(t *testing.T, conn *websocket.Conn, f *fakeApp) { sendAuth(t, conn, f.accessToken) },
			wantCode: "unavailable", wantStatus: websocket.StatusTryAgainLater,
		},
		{
			name: "another message first",
			send: func(t *testing.T, conn *websocket.Conn, _ *fakeApp) {
				sendJSON(t, conn, map[string]any{"type": "acquire"})
			},
			wantCode: "invalid", wantField: "type", wantStatus: websocket.StatusPolicyViolation,
		},
		{
			name: "binary frame",
			send: func(t *testing.T, conn *websocket.Conn, f *fakeApp) {
				body := jsonObject(t, map[string]any{"type": "auth", "access_token": f.accessToken})
				if err := conn.Write(t.Context(), websocket.MessageBinary, []byte(body)); err != nil {
					t.Fatal(err)
				}
			},
			wantCode: "invalid", wantField: "frame", wantStatus: websocket.StatusPolicyViolation,
		},
		{
			name: "unknown field",
			send: func(t *testing.T, conn *websocket.Conn, f *fakeApp) {
				sendJSON(t, conn, map[string]any{"type": "auth", "access_token": f.accessToken, "remember": true})
			},
			wantCode: "invalid", wantField: "body", wantStatus: websocket.StatusPolicyViolation,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				f := newFakeApp()
				f.authErr = tc.authErr
				c := newFakeComputer()

				conn, stop := startScreen(t, f, c, discardLogs())
				defer stop()

				tc.send(t, conn, f)
				wantError(t, conn, errorWant{replyTo: "auth", code: tc.wantCode, field: tc.wantField})
				wantClose(t, conn, tc.wantStatus)

				if calls := c.recorded(); len(calls) != 0 {
					t.Errorf("calls = %+v, want none from a refused socket", calls)
				}
			})
		})
	}
}

func TestNew_screenOrigin(t *testing.T) {
	t.Parallel()

	public := http.Config{PublicOrigin: publicOrigin}
	proxied := http.Config{Mode: http.ModeProxy, Addr: "127.0.0.1:9000"}

	cases := []struct {
		name        string
		cfg         http.Config
		origins     []string
		wantUpgrade bool
	}{
		{"the public origin", public, []string{publicOrigin}, true},
		{"no origin, as from a native client", public, nil, true},
		{"another site", public, []string{"https://evil.example"}, false},
		{"the Host the request names", public, []string{"http://dalbang.test"}, false},
		{"another scheme", public, []string{"http://dalbang.example"}, false},
		{"another port", public, []string{"https://dalbang.example:8443"}, false},
		{"a sandboxed page", public, []string{"null"}, false},
		{"two origins", public, []string{publicOrigin, publicOrigin}, false},
		{"configured with a default port and a slash", http.Config{PublicOrigin: "HTTPS://Dalbang.Example:443/"}, []string{"https://dalbang.example"}, true},
		{"configured plain on loopback", http.Config{PublicOrigin: "http://127.0.0.1:8080"}, []string{"http://127.0.0.1:8080"}, true},
		{"configured plain on port 80", http.Config{PublicOrigin: "http://localhost:80"}, []string{"http://localhost"}, true},
		{"loopback by default: the address it listens on", http.Config{Addr: "localhost:9000"}, []string{"http://localhost:9000"}, true},
		{"loopback by default: another name for it", http.Config{}, []string{"http://localhost:8080"}, false},
		{"none configured: a page", proxied, []string{"http://127.0.0.1:9000"}, false},
		{"none configured: an empty origin", proxied, []string{""}, false},
		{"none configured: a native client", proxied, nil, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				h, err := http.New(newFakeApp(), tc.cfg, testVersion, discardLogs())
				if err != nil {
					t.Fatal(err)
				}

				client, stop := serveOnPipes(h)
				defer stop()

				conn, resp, err := websocket.Dial(t.Context(), screenURL, &websocket.DialOptions{
					HTTPClient: client,
					HTTPHeader: originHeader(tc.origins...),
				})
				if tc.wantUpgrade {
					if err != nil {
						t.Fatalf("dial: %v", err)
					}

					_ = conn.CloseNow()

					return
				}

				if err == nil {
					_ = conn.CloseNow()
					t.Fatal("the handshake upgraded, want 403")
				}

				var body map[string]any
				if resp == nil || json.NewDecoder(resp.Body).Decode(&body) != nil || resp.StatusCode != 403 || body["code"] != "forbidden" {
					t.Errorf("answer = %+v %v, want 403 with code forbidden", resp, body)
				}
			})
		})
	}
}

// TestNew_publicOrigin: an origin a browser can never send would refuse
// every page, so New and Validate refuse it and name the field.
func TestNew_publicOrigin(t *testing.T) {
	t.Parallel()

	for _, origin := range []string{
		"dalbang.example",
		"wss://dalbang.example",
		"https://",
		"https://dalbang.example/app",
		"https://ada@dalbang.example",
		"https://dalbang.example?tab=1",
		"https://dalbang.example#top",
	} {
		cfg := http.Config{PublicOrigin: origin}

		if _, err := http.New(newFakeApp(), cfg, testVersion, discardLogs()); err == nil {
			t.Errorf("New took public origin %q, want an error", origin)
		}

		if field, ok := errors.AsType[*http.FieldError](cfg.Validate()); !ok || field.Field != "public_origin" {
			t.Errorf("Validate with public origin %q: %v, want a FieldError for public_origin", origin, cfg.Validate())
		}
	}
}

// lockedBuffer collects the log lines that every goroutine writes.
type lockedBuffer struct {
	mu sync.Mutex
	// +checklocks:mu
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

func TestNew_screenTokenStaysOutOfLogs(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var logs lockedBuffer

		logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		f := newFakeApp()
		c := newFakeComputer()
		wrong := rand.Text()

		client, stop := serveOnPipes(newComputerHandler(t, f, c, logger))
		defer stop()

		refused := dialScreen(t, client, originHeader(publicOrigin))
		sendAuth(t, refused, wrong)
		wantError(t, refused, errorWant{replyTo: "auth", code: "unauthenticated"})
		wantClose(t, refused, websocket.StatusPolicyViolation)

		const failure = "rfb: connection reset by the guest"

		accepted := dialScreen(t, client, originHeader(publicOrigin))
		sendAuth(t, accepted, f.accessToken)
		synctest.Wait()

		c.watchEnd <- errors.New(failure)

		wantError(t, accepted, errorWant{code: "internal"})
		wantClose(t, accepted, websocket.StatusInternalError)
		synctest.Wait()

		out := logs.String()
		if !strings.Contains(out, failure) || !strings.Contains(out, "/v1/computer/screen") {
			t.Fatalf("the logs hold neither the failure nor the requests, so they prove nothing:\n%s", out)
		}

		for name, token := range map[string]string{"refused": wrong, "accepted": f.accessToken} {
			if strings.Contains(out, token) {
				t.Errorf("the logs hold the %s token:\n%s", name, out)
			}
		}
	})
}

func TestNew_screenMessageSize(t *testing.T) {
	t.Parallel()

	const head, tail = `{"type":"text","text":"`, `"}`

	// padded is a text message of n bytes.
	padded := func(n int) string { return head + strings.Repeat("a", n-len(head)-len(tail)) + tail }

	cases := []struct {
		name     string
		message  string
		wantText string
	}{
		{"the longest valid text, escaped", head + strings.Repeat(`\ud83d\ude00`, 4096) + tail, strings.Repeat("😀", 4096)},
		{"at the limit", padded(maxMessageBytes), strings.Repeat("a", maxMessageBytes-len(head)-len(tail))},
		{"a byte past the limit", padded(maxMessageBytes + 1), ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				f := newFakeApp()
				c := newFakeComputer()

				conn, stop := startScreen(t, f, c, discardLogs())
				defer stop()

				sendAuth(t, conn, f.accessToken)
				sendText(t, conn, tc.message)
				synctest.Wait()

				var want []any
				if tc.wantText != "" {
					want = []any{inputCall{p: f.principal, in: port.TextInput{Text: tc.wantText}}}
				}

				if calls := useCases(c.recorded()); !reflect.DeepEqual(calls, want) {
					t.Errorf("calls = %.200v, want %.200v", calls, want)
				}

				if tc.wantText == "" {
					wantClose(t, conn, websocket.StatusMessageTooBig)
				}
			})
		})
	}
}

func TestNew_screenRateLimit(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := newFakeApp()
		c := newFakeComputer()

		conn, stop := startScreen(t, f, c, discardLogs())
		defer stop()

		sendAuth(t, conn, f.accessToken)

		inputs := func() int {
			synctest.Wait()

			n := 0

			for _, call := range c.recorded() {
				if _, ok := call.(inputCall); ok {
					n++
				}
			}

			return n
		}
		move := func(times int) {
			for i := range times {
				sendJSON(t, conn, map[string]any{"type": "pointer", "x": i, "y": i, "buttons": 0})
			}
		}

		move(pointerBurst)

		if n := inputs(); n != pointerBurst {
			t.Fatalf("%d of a burst of %d moves reached the screen", n, pointerBurst)
		}

		time.Sleep(time.Second)
		move(pointerBurst)

		if n := inputs(); n != 2*pointerBurst {
			t.Fatalf("%d moves reached the screen after a second's refill, want %d", n, 2*pointerBurst)
		}

		move(1)
		wantError(t, conn, errorWant{code: "rate_limited"})
		wantClose(t, conn, websocket.StatusPolicyViolation)

		if n := inputs(); n != 2*pointerBurst {
			t.Errorf("%d moves reached the screen, want the one past the budget refused", n)
		}
	})
}

// readToClose reads until the socket closes, answering pings meanwhile, and
// returns the last frame and the close status.
func readToClose(conn *websocket.Conn) ([]byte, websocket.StatusCode) {
	var last []byte

	for {
		_, data, err := conn.Read(context.Background())
		if err != nil {
			return last, websocket.CloseStatus(err)
		}

		last = data
	}
}

func inputCalls(calls []any) []inputCall {
	var out []inputCall

	for _, call := range calls {
		if in, ok := call.(inputCall); ok {
			out = append(out, in)
		}
	}

	return out
}

// TestNew_screenRateLimitLeavesRoomToType: a holder that moves the pointer at
// the documented 240 Hz while it types eight characters a second stays
// connected, since keys do not compete with pointer moves. Keys still have a
// budget of their own, which a flood of them runs out.
func TestNew_screenRateLimitLeavesRoomToType(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := newFakeApp()
		c := newFakeComputer()

		conn, stop := startScreen(t, f, c, discardLogs())
		defer stop()

		sendAuth(t, conn, f.accessToken)

		// The reader answers the server's pings until the socket closes.
		var (
			reader sync.WaitGroup
			last   []byte
			status websocket.StatusCode
		)

		closed := make(chan struct{})

		reader.Go(func() {
			defer close(closed)

			last, status = readToClose(conn)
		})

		const seconds, moves, keys = 60, 240, 16

		for second := range seconds {
			for i := range moves {
				sendJSON(t, conn, map[string]any{"type": "pointer", "x": i, "y": second, "buttons": 0})
			}

			for i := range keys {
				sendJSON(t, conn, map[string]any{"type": "key", "keysym": 97, "down": i%2 == 0})
			}

			time.Sleep(time.Second)
		}

		synctest.Wait()

		select {
		case <-closed:
			t.Fatalf("the server closed the socket with status %v", status)
		default:
		}

		if n, want := len(inputCalls(c.recorded())), seconds*(moves+keys); n != want {
			t.Fatalf("%d inputs reached the screen, want all %d", n, want)
		}

		for range otherBurst + 1 {
			sendJSON(t, conn, map[string]any{"type": "key", "keysym": 97, "down": false})
		}

		reader.Wait()

		if status != websocket.StatusPolicyViolation || !strings.Contains(string(last), `"rate_limited"`) {
			t.Errorf("a flood of keys closed the socket with status %v after %q, want %v after a rate_limited error", status, last, websocket.StatusPolicyViolation)
		}
	})
}

func TestNew_screenLeaseEndsWithSocket(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		// end ends the socket after it acquired the lease.
		end func(t *testing.T, conn *websocket.Conn, c *fakeComputer)
		// releasedFirst: the client released the lease before the socket
		// ended, so the end must not release it again.
		releasedFirst bool
	}{
		{
			name: "client closes",
			end: func(t *testing.T, conn *websocket.Conn, _ *fakeComputer) {
				if err := conn.Close(websocket.StatusNormalClosure, ""); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "connection drops",
			end:  func(_ *testing.T, conn *websocket.Conn, _ *fakeComputer) { _ = conn.CloseNow() },
		},
		{
			name: "computer leaves Ready",
			end: func(t *testing.T, conn *websocket.Conn, c *fakeComputer) {
				c.watchEnd <- fmt.Errorf("hibernated: %w", port.ErrConflict)

				wantError(t, conn, errorWant{code: "conflict"})
				wantClose(t, conn, websocket.StatusNormalClosure)
			},
		},
		{
			name: "client released first",
			end: func(t *testing.T, conn *websocket.Conn, _ *fakeComputer) {
				sendJSON(t, conn, map[string]any{"type": "release"})
				readJSONFrame(t, conn)

				_ = conn.CloseNow()
			},
			releasedFirst: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				f := newFakeApp()
				c := newFakeComputer()

				conn, stop := startScreen(t, f, c, discardLogs())
				defer stop()

				sendAuth(t, conn, f.accessToken)
				sendJSON(t, conn, map[string]any{"type": "acquire"})
				readJSONFrame(t, conn)

				tc.end(t, conn, c)
				synctest.Wait()

				release := releaseCall{p: f.principal, lease: "lease-1"}
				calls := c.recorded()
				releases := 0

				for _, call := range calls {
					if call == any(release) {
						releases++
					}
				}

				if releases != 1 || !tc.releasedFirst && calls[len(calls)-1] != any(release) {
					t.Errorf("calls = %+v, want one release of the lease, and last unless the client released it", calls)
				}
			})
		})
	}
}

// TestNew_screenReleaseOnCloseLogs: the release that closing a socket makes
// logs an error only when the app failed, not when it no longer knows a lease
// that ended long ago, which it refuses as forbidden.
func TestNew_screenReleaseOnCloseLogs(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		err       error
		wantError bool
	}{
		{"a forgotten lease", fmt.Errorf("release the screen: %w", port.ErrForbidden), false},
		{"a release the store refused", fmt.Errorf("release the screen: %w", port.ErrUnavailable), true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				var logs lockedBuffer

				f := newFakeApp()
				c := newFakeComputer()
				c.releaseErr = tc.err

				conn, stop := startScreen(t, f, c, slog.New(slog.NewJSONHandler(&logs, nil)))
				defer stop()

				sendAuth(t, conn, f.accessToken)
				sendJSON(t, conn, map[string]any{"type": "acquire"})
				readJSONFrame(t, conn)

				_ = conn.CloseNow()
				synctest.Wait()

				if got := strings.Contains(logs.String(), `"level":"ERROR"`); got != tc.wantError {
					t.Errorf("an error was logged: %t, want %t:\n%s", got, tc.wantError, logs.String())
				}
			})
		})
	}
}

func TestNew_screenKeepAlive(t *testing.T) {
	t.Parallel()

	t.Run("an answering client stays", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			f := newFakeApp()
			c := newFakeComputer()
			closed := make(chan struct{})

			var reader sync.WaitGroup
			defer reader.Wait()

			conn, stop := startScreen(t, f, c, discardLogs())
			defer stop()

			sendAuth(t, conn, f.accessToken)

			reader.Go(func() {
				defer close(closed)

				_, _ = closeStatus(conn)
			})

			time.Sleep(10 * pingInterval)
			synctest.Wait()

			select {
			case <-closed:
				t.Fatal("the server closed a socket whose client answers its pings")
			default:
			}
		})
	})

	t.Run("a client that stops answering is cut off", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			f := newFakeApp()
			c := newFakeComputer()

			var reader sync.WaitGroup
			defer reader.Wait()

			client, stop := serveOnPipes(newComputerHandler(t, f, c, discardLogs()))
			defer stop()

			conn, _, err := websocket.Dial(t.Context(), screenURL, &websocket.DialOptions{
				HTTPClient:     client,
				OnPingReceived: func(context.Context, []byte) bool { return false },
			})
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			defer func() { _ = conn.CloseNow() }()

			sendAuth(t, conn, f.accessToken)
			sendJSON(t, conn, map[string]any{"type": "acquire"})
			readJSONFrame(t, conn)

			// The client reads on, so each ping reaches it, but sends no pong.
			reader.Go(func() { _, _ = closeStatus(conn) })

			released := func() bool {
				synctest.Wait()

				calls := c.recorded()

				return calls[len(calls)-1] == any(releaseCall{p: f.principal, lease: "lease-1"})
			}

			time.Sleep(pingInterval + pongTimeout - time.Nanosecond)

			if released() {
				t.Fatalf("the socket ended before the pong was %v late", pongTimeout)
			}

			time.Sleep(time.Nanosecond)

			if !released() {
				t.Fatalf("the socket of a client silent for %v still holds its lease", pingInterval+pongTimeout)
			}
		})
	})
}

// A viewer that stops reading must not hold up the screen: its socket ends
// once a frame has waited 10 s to go out.
func TestNew_screenSlowViewer(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := newFakeApp()
		c := newFakeComputer()
		c.views = []port.ScreenView{port.ScreenResize{Width: 1280, Height: 800}}

		conn, stop := startScreen(t, f, c, discardLogs())
		defer stop()

		sendAuth(t, conn, f.accessToken)
		sendJSON(t, conn, map[string]any{"type": "acquire"})

		released := func() bool {
			synctest.Wait()

			calls := c.recorded()

			return calls[len(calls)-1] == any(releaseCall{p: f.principal, lease: "lease-1"})
		}

		time.Sleep(writeTimeout - time.Nanosecond)

		if released() {
			t.Fatalf("the socket ended before a frame waited %v", writeTimeout)
		}

		time.Sleep(time.Nanosecond)

		if !released() {
			t.Fatalf("the socket of a viewer that has not read for %v still holds its lease", writeTimeout)
		}
	})
}

func TestNew_screenMalformedMessages(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		binary    bool
		message   string
		replyTo   string
		wantField string
	}{
		{"binary frame", true, `{"type":"acquire"}`, "", "frame"},
		{"not JSON", false, "acquire", "", "frame"},
		{"an array", false, `[]`, "", "frame"},
		{"data after the object", false, `{"type":"acquire"} {}`, "", "frame"},
		{"no type", false, `{}`, "", "type"},
		{"unknown type", false, `{"type":"scroll","dy":3}`, "", "type"},
		{"a second auth", false, `{"type":"auth","access_token":"` + rand.Text() + `"}`, "", "type"},
		{"unknown field", false, `{"type":"key","keysym":65,"down":true,"repeat":true}`, "key", "body"},
		{"wrong JSON type", false, `{"type":"pointer","x":"10","y":0,"buttons":0}`, "pointer", "x"},
		{"a field of another type", false, `{"type":"acquire","text":"hi"}`, "acquire", "body"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				f := newFakeApp()
				c := newFakeComputer()

				conn, stop := startScreen(t, f, c, discardLogs())
				defer stop()

				sendAuth(t, conn, f.accessToken)

				typ := websocket.MessageText
				if tc.binary {
					typ = websocket.MessageBinary
				}

				if err := conn.Write(t.Context(), typ, []byte(tc.message)); err != nil {
					t.Fatal(err)
				}

				wantError(t, conn, errorWant{replyTo: tc.replyTo, code: "invalid", field: tc.wantField})
				wantClose(t, conn, websocket.StatusPolicyViolation)
				synctest.Wait()

				if calls := useCases(c.recorded()); len(calls) != 0 {
					t.Errorf("calls = %+v, want none for a malformed message", calls)
				}
			})
		})
	}
}

func TestNew_screenUseCaseErrors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		err       error
		message   map[string]any
		wantCode  string
		wantField string
	}{
		{"input without the lease", port.ErrForbidden, map[string]any{"type": "key", "keysym": 65, "down": true}, "forbidden", ""},
		{"renew after expiry", port.ErrExpired, map[string]any{"type": "renew"}, "expired", ""},
		{"acquire while asleep", &port.TransitionError{From: port.StateHibernated, To: port.StateReady}, map[string]any{"type": "acquire"}, "conflict", ""},
		{"release of another's lease", port.ErrForbidden, map[string]any{"type": "release"}, "forbidden", ""},
		{"input the screen refuses", &port.InvalidError{Field: "keysym", Reason: "must not be 0"}, map[string]any{"type": "key", "keysym": 0, "down": true}, "invalid", "keysym"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				f := newFakeApp()
				c := newFakeComputer()
				c.leaseErr = fmt.Errorf("screen: %w", tc.err)

				conn, stop := startScreen(t, f, c, discardLogs())
				defer stop()

				sendAuth(t, conn, f.accessToken)

				replyTo, _ := tc.message["type"].(string)

				for range 2 {
					sendJSON(t, conn, tc.message)
					wantError(t, conn, errorWant{replyTo: replyTo, code: tc.wantCode, field: tc.wantField})
				}
			})
		})
	}
}
