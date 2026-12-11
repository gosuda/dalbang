package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	nethttp "net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"gosuda.org/dalbang/internal/port"
)

// TestServe_firstRunAndRestart runs the built binary as an operator would:
// a first run on loopback logs one setup token, which claims the instance,
// and GET /v1/server tells clients before and after the claim; the admin
// invites a member; a replayed refresh token revokes its session;
// the computer routes say why this build runs no computer; SIGTERM stops the
// server cleanly; and a restart on the same data
// directory logs no token and keeps every account. No log line holds the
// model key.
func TestServe_firstRunAndRestart(t *testing.T) {
	bin := buildBinary(t)
	dir := t.TempDir()
	configPath := filepath.Join(dir, "dalbang.toml")
	if err := os.WriteFile(configPath, []byte("[providers.xai]\napi_key_env = \"XAI_API_KEY\"\n[[providers.xai.models]]\nid = \"grok-5\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	modelKey := rand.Text()
	env := []string{
		"DALBANG_DATA_DIR=" + filepath.Join(dir, "data"),
		"DALBANG_LISTEN_ADDR=127.0.0.1:0",
		"XAI_API_KEY=" + modelKey,
	}

	first := startServe(t, bin, configPath, env)
	info, err := os.Stat(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o700 {
		t.Errorf("data directory mode %v, want 0700: it holds the database, its backups and the ACME account key", mode)
	}
	token := first.onlySetupToken(t)
	wantSetupClaimed(t, first, false)
	admin, member := enroll(t, first, token)
	wantSetupClaimed(t, first, true)
	wantServerStatus(t, first, admin, port.ServerStatus{Voice: port.Unavailable, Realtime: port.Unavailable})
	refusesComputers(t, first, admin)
	first.expect(t, get("/healthz"), nethttp.StatusOK)
	first.expect(t, get("/readyz"), nethttp.StatusOK)
	firstLog := first.stop(t, syscall.SIGTERM)
	if n := strings.Count(firstLog, token); n != 1 {
		t.Errorf("the first run's log holds the setup token %d times, want once", n)
	}

	second := startServe(t, bin, configPath, env)
	if tokens := second.setupTokens(t); len(tokens) != 0 {
		t.Errorf("a claimed instance logged setup tokens %q", tokens)
	}
	for _, c := range []credentialsBody{admin, member} {
		second.expect(t, post("/v1/sessions", c), nethttp.StatusCreated)
	}
	second.expect(t, get("/readyz"), nethttp.StatusOK)
	wantSetupClaimed(t, second, true)
	secondLog := second.stop(t, syscall.SIGINT)

	if strings.Contains(firstLog+secondLog, modelKey) {
		t.Error("the log holds the model key")
	}
	if strings.Contains(secondLog, token) {
		t.Error("the restart logged the old setup token")
	}
}

// TestServe_voiceStatus runs the binary with a speech endpoint and an
// OpenAI realtime model whose provider key pays for nothing else: the
// server starts, which no provider is asked to allow, and reports voice and
// realtime available. No log line holds either key.
func TestServe_voiceStatus(t *testing.T) {
	bin := buildBinary(t)
	dir := t.TempDir()
	configPath := filepath.Join(dir, "dalbang.toml")
	config := "[speech]\nbase_url = \"http://127.0.0.1:9/v1\"\ndialect = \"xai\"\napi_key_env = \"SPEECH_KEY\"\n" +
		"realtime_model = \"openai/gpt-realtime-2.1\"\nrealtime_transcription_model = \"gpt-4o-transcribe\"\n" +
		"[providers.openai]\napi_key_env = \"OPENAI_API_KEY\"\n"
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}

	speechKey, openAIKey := rand.Text(), rand.Text()
	p := startServe(t, bin, configPath, []string{
		"DALBANG_DATA_DIR=" + filepath.Join(dir, "data"),
		"DALBANG_LISTEN_ADDR=127.0.0.1:0",
		"SPEECH_KEY=" + speechKey,
		"OPENAI_API_KEY=" + openAIKey,
	})

	admin, _ := enroll(t, p, p.onlySetupToken(t))
	wantServerStatus(t, p, admin, port.ServerStatus{Voice: port.Available, Realtime: port.Available})

	if log := p.stop(t, syscall.SIGTERM); strings.Contains(log, speechKey) || strings.Contains(log, openAIKey) {
		t.Error("the log holds a key")
	}
}

// TestServe_listenFailure: a start that cannot bind its address must fail
// before it touches the data directory or issues a setup token, which would
// replace the token of the last good start with one nobody can use, and must
// name the setting to change.
func TestServe_listenFailure(t *testing.T) {
	bin := buildBinary(t)
	dir := t.TempDir()

	var lc net.ListenConfig
	taken, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = taken.Close() })

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	cmd := exec.CommandContext(ctx, bin, "serve")
	cmd.Dir = dir
	cmd.Env = []string{
		"DALBANG_DATA_DIR=" + filepath.Join(dir, "data"),
		"DALBANG_LISTEN_ADDR=" + taken.Addr().String(),
	}

	out, err := cmd.CombinedOutput()
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 1 {
		t.Fatalf("dalbang serve on a taken address: %v, want exit status 1\n%s", err, out)
	}

	for _, phrase := range []string{"listen.addr", "DALBANG_LISTEN_ADDR", "address already in use"} {
		if !bytes.Contains(out, []byte(phrase)) {
			t.Errorf("the failure does not say %q:\n%s", phrase, out)
		}
	}
	if bytes.Contains(out, []byte("setup_token")) {
		t.Errorf("a start that could not listen logged a setup token:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "data")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("data directory after the failed start: %v, want none", err)
	}
}

// TestServeCommand_failedStartFreesAddress: a start that fails after it
// bound the address, while it opens storage or migrates it, returns with the
// address free again.
func TestServeCommand_failedStartFreesAddress(t *testing.T) {
	cases := map[string]func(t *testing.T, dir string) string{
		"data directory under a file": func(t *testing.T, dir string) string {
			blocker := filepath.Join(dir, "blocker")
			if err := os.WriteFile(blocker, nil, 0o600); err != nil {
				t.Fatal(err)
			}

			return filepath.Join(blocker, "data")
		},
		"database that is not SQLite": func(t *testing.T, dir string) string {
			data := filepath.Join(dir, "data")
			if err := os.Mkdir(data, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(data, "dalbang.db"), bytes.Repeat([]byte("not a database\n"), 64), 0o600); err != nil {
				t.Fatal(err)
			}

			return data
		},
	}

	for name, dataDir := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)

			var lc net.ListenConfig
			free, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			addr := free.Addr().String()
			if err := free.Close(); err != nil {
				t.Fatal(err)
			}

			t.Setenv("DALBANG_DATA_DIR", dataDir(t, dir))
			t.Setenv("DALBANG_LISTEN_ADDR", addr)

			if err := serveCommand(nil); err == nil {
				t.Fatal("serveCommand succeeded, want a failed start")
			}

			again, err := lc.Listen(t.Context(), "tcp", addr)
			if err != nil {
				t.Fatalf("listen on %s after the failed start: %v; the start kept its listener", addr, err)
			}
			_ = again.Close()
		})
	}
}

// enroll claims the instance with token, signs the admin in, invites a
// member who accepts, and shows that replaying the member's first refresh
// token revokes the session it rotated into. It returns both credentials.
func enroll(t *testing.T, p *serveProcess, token string) (admin, member credentialsBody) {
	t.Helper()

	admin = credentialsBody{Email: "ada@example.com", Password: rand.Text()}
	member = credentialsBody{Email: "grace@example.com", Password: rand.Text()}

	claim := setupBody{Token: token, Email: admin.Email, Name: "Ada", Password: admin.Password}
	adminSession := decodeAnswer[sessionBody](t, p.expect(t, post("/v1/setup", claim), nethttp.StatusCreated))
	p.expect(t, post("/v1/sessions", admin), nethttp.StatusCreated)

	asked := inviteRequestBody{Email: member.Email, Role: "member"}
	invite := decodeAnswer[inviteBody](t, p.expect(t, post("/v1/invites", asked).as(adminSession.AccessToken), nethttp.StatusCreated))
	acceptance := inviteAcceptanceBody{Code: invite.Code, Email: member.Email, Name: "Grace", Password: member.Password}
	memberSession := decodeAnswer[sessionBody](t, p.expect(t, post("/v1/invites/accept", acceptance), nethttp.StatusCreated))

	me := decodeAnswer[accountBody](t, p.expect(t, get("/v1/me").as(memberSession.AccessToken), nethttp.StatusOK))
	if me.Email != member.Email || me.Role != "member" {
		t.Errorf("GET /v1/me = %+v, want the invited member", me)
	}

	replayed := refreshBody{RefreshToken: memberSession.RefreshToken}
	rotated := decodeAnswer[sessionBody](t, p.expect(t, post("/v1/sessions/refresh", replayed), nethttp.StatusOK))
	p.expect(t, post("/v1/sessions/refresh", replayed), nethttp.StatusUnauthorized)
	p.expect(t, get("/v1/me").as(rotated.AccessToken), nethttp.StatusUnauthorized)
	p.expect(t, post("/v1/sessions/refresh", refreshBody{RefreshToken: rotated.RefreshToken}), nethttp.StatusUnauthorized)

	return admin, member
}

// wantSetupClaimed checks what GET /v1/server, which needs no session, says
// of the claim.
func wantSetupClaimed(t *testing.T, p *serveProcess, want bool) {
	t.Helper()

	got := decodeAnswer[map[string]any](t, p.expect(t, get("/v1/server"), nethttp.StatusOK))
	if len(got) != 1 || got["setup_claimed"] != want {
		t.Errorf("GET /v1/server = %v, want setup_claimed %t", got, want)
	}
}

// wantServerStatus checks GET /v1/server/status for c's session: voice and
// realtime as want says, and a disk state measured on the data directory,
// whichever state the test host's disk is in, so want.Disk is not read.
func wantServerStatus(t *testing.T, p *serveProcess, c credentialsBody, want port.ServerStatus) {
	t.Helper()

	session := decodeAnswer[sessionBody](t, p.expect(t, post("/v1/sessions", c), nethttp.StatusCreated))
	p.expect(t, get("/v1/server/status"), nethttp.StatusUnauthorized)

	got := decodeAnswer[map[string]any](t, p.expect(t, get("/v1/server/status").as(session.AccessToken), nethttp.StatusOK))
	if disk := got["disk"]; len(got) != 5 || got["voice"] != string(want.Voice) || got["realtime"] != string(want.Realtime) || disk != "ok" && disk != "nearly_full" ||
		got["push"] != "unavailable" || got["email"] != "unavailable" {
		t.Errorf("GET /v1/server/status = %v, want voice %s, realtime %s, push and email unavailable on loopback without [mail], and the disk ok or nearly_full", got, want.Voice, want.Realtime)
	}
}

// refusesComputers holds a build without a computer backend to its error
// contract: the computer routes stay served, and each one, the live screen
// included, tells the client that no computer runs here and what the
// operator does about it.
func refusesComputers(t *testing.T, p *serveProcess, c credentialsBody) {
	t.Helper()

	session := decodeAnswer[sessionBody](t, p.expect(t, post("/v1/sessions", c), nethttp.StatusCreated))
	want := errorBody{Code: "unavailable", Message: port.ErrNoComputerBackend.Error()}

	for _, r := range []request{get("/v1/computer"), post("/v1/computer/wake", nil), post("/v1/computer/recover", nil)} {
		if got := decodeAnswer[errorBody](t, p.expect(t, r.as(session.AccessToken), nethttp.StatusServiceUnavailable)); got != want {
			t.Errorf("%s %s: %+v, want %+v", r.method, r.path, got, want)
		}
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	conn := dialScreen(t, p.base, session.AccessToken)

	_, frame, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read the screen: %v", err)
	}
	if got := decodeAnswer[errorBody](t, frame); got != want {
		t.Errorf("screen frame %s, want an error frame with %+v", frame, want)
	}
	if _, _, err := conn.Read(ctx); websocket.CloseStatus(err) != websocket.StatusTryAgainLater {
		t.Errorf("screen after the error: %v, want close status %d", err, websocket.StatusTryAgainLater)
	}
}

// dialScreen opens the live screen of the server at base, as a client that
// is not a browser, and authenticates with accessToken.
func dialScreen(t *testing.T, base, accessToken string) *websocket.Conn {
	t.Helper()

	conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(base, "http")+"/v1/computer/screen", nil)
	if err != nil {
		t.Fatalf("dial the screen: %v", err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })

	auth, err := json.Marshal(map[string]string{"type": "auth", "access_token": accessToken})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Write(t.Context(), websocket.MessageText, auth); err != nil {
		t.Fatalf("authenticate the screen: %v", err)
	}

	return conn
}

func buildBinary(t *testing.T) string {
	t.Helper()

	bin := filepath.Join(t.TempDir(), "dalbang")
	out, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, ".").CombinedOutput()
	if err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	return bin
}

// serveProcess is a running dalbang serve and the log lines it has written.
type serveProcess struct {
	api

	cmd *exec.Cmd

	reading sync.WaitGroup
	// ended closes once the process has closed its log; readErr is final
	// by then.
	ended   chan struct{}
	readErr error

	mu sync.Mutex
	// +checklocks:mu
	lines []string
}

// startServe starts dalbang serve with only env as its environment and
// returns once it listens.
func startServe(t *testing.T, bin, configPath string, env []string) *serveProcess {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), bin, "serve", "-config", configPath)
	cmd.Env = env
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	p := &serveProcess{cmd: cmd, ended: make(chan struct{})}
	listening := make(chan string, 1)
	p.reading.Go(func() { p.read(stderr, listening) })

	select {
	case addr := <-listening:
		p.base = "http://" + addr
	case <-p.ended:
		p.reading.Wait()
		_ = cmd.Wait()
		t.Fatalf("dalbang serve ended before it listened:\n%s", p.log())
	case <-time.After(time.Minute):
		t.Fatalf("dalbang serve did not listen within a minute:\n%s", p.log())
	}

	return p
}

// read keeps every log line and sends the address of the first listener.
func (p *serveProcess) read(stderr io.Reader, listening chan<- string) {
	defer close(p.ended)

	lines := bufio.NewScanner(stderr)
	for lines.Scan() {
		p.mu.Lock()
		p.lines = append(p.lines, lines.Text())
		p.mu.Unlock()

		var entry struct {
			Msg  string `json:"msg"`
			Addr string `json:"addr"`
		}
		if json.Unmarshal(lines.Bytes(), &entry) == nil && entry.Msg == "listening" {
			select {
			case listening <- entry.Addr:
			default:
			}
		}
	}
	p.readErr = lines.Err()
}

func (p *serveProcess) log() string {
	p.mu.Lock()
	defer p.mu.Unlock()

	return strings.Join(p.lines, "\n")
}

// setupTokens returns the setup tokens logged so far, each a JSON log line
// with a setup_token attribute.
func (p *serveProcess) setupTokens(t *testing.T) []string {
	t.Helper()

	var tokens []string
	for line := range strings.Lines(p.log()) {
		var entry struct {
			Token string `json:"setup_token"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("log line %q is not JSON: %v", line, err)
		}
		if entry.Token != "" {
			tokens = append(tokens, entry.Token)
		}
	}

	return tokens
}

func (p *serveProcess) onlySetupToken(t *testing.T) string {
	t.Helper()

	tokens := p.setupTokens(t)
	if len(tokens) != 1 {
		t.Fatalf("logged %d setup tokens, want 1:\n%s", len(tokens), p.log())
	}

	return tokens[0]
}

// stop sends sig, requires a clean exit, and returns the whole log.
func (p *serveProcess) stop(t *testing.T, sig os.Signal) string {
	t.Helper()

	if err := p.cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}

	select {
	case <-p.ended:
	case <-time.After(time.Minute):
		t.Fatalf("dalbang serve did not stop within a minute of %v:\n%s", sig, p.log())
	}
	p.reading.Wait()

	if p.readErr != nil {
		t.Errorf("read the log: %v", p.readErr)
	}
	if err := p.cmd.Wait(); err != nil {
		t.Errorf("dalbang serve after %v: %v\n%s", sig, err, p.log())
	}

	return p.log()
}

// request is one API call: body, unless nil, goes as JSON, and bearer,
// unless empty, as the access token.
type request struct {
	method string
	path   string
	bearer string
	body   any
}

func get(path string) request { return request{method: nethttp.MethodGet, path: path} }

func post(path string, body any) request {
	return request{method: nethttp.MethodPost, path: path, body: body}
}

func (r request) as(bearer string) request {
	r.bearer = bearer

	return r
}

// api is the HTTP API of a running server at base.
type api struct {
	base string
}

// expect sends r, requires the status want, and returns the answer.
func (a api) expect(t *testing.T, r request, want int) []byte {
	t.Helper()

	resp, err := nethttp.DefaultClient.Do(r.build(t, a.base))
	if err != nil {
		t.Fatalf("%s %s: %v", r.method, r.path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: %v", r.method, r.path, err)
	}
	if resp.StatusCode != want {
		t.Fatalf("%s %s: status %d, want %d: %s", r.method, r.path, resp.StatusCode, want, answer)
	}

	return answer
}

func (r request) build(t *testing.T, base string) *nethttp.Request {
	t.Helper()

	var payload io.Reader = nethttp.NoBody
	if r.body != nil {
		encoded, err := json.Marshal(r.body)
		if err != nil {
			t.Fatal(err)
		}
		payload = bytes.NewReader(encoded)
	}

	req, err := nethttp.NewRequestWithContext(t.Context(), r.method, base+r.path, payload)
	if err != nil {
		t.Fatal(err)
	}
	if r.body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if r.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+r.bearer)
	}

	return req
}

func decodeAnswer[T any](t *testing.T, answer []byte) T {
	t.Helper()

	var v T
	if err := json.Unmarshal(answer, &v); err != nil {
		t.Fatalf("decode %s: %v", answer, err)
	}

	return v
}

// The wire shapes of the API, written here rather than imported, so the
// test holds the server to the JSON a client sends and reads.
type (
	setupBody struct {
		Token    string `json:"token"`
		Email    string `json:"email"`
		Name     string `json:"name"`
		Password string `json:"password"`
	}
	credentialsBody struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	refreshBody struct {
		RefreshToken string `json:"refresh_token"`
	}
	inviteRequestBody struct {
		Email string `json:"email"`
		Role  string `json:"role"`
	}
	inviteAcceptanceBody struct {
		Code     string `json:"code"`
		Email    string `json:"email"`
		Name     string `json:"name"`
		Password string `json:"password"`
	}
	sessionBody struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	inviteBody struct {
		Code string `json:"code"`
	}
	accountBody struct {
		ID    port.AccountID `json:"id"`
		Email string         `json:"email"`
		Role  string         `json:"role"`
	}
	errorBody struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
)
