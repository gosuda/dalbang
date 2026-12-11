package cdp_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"

	"gosuda.org/dalbang/internal/port"
)

// fakeChrome is a DevTools endpoint reached only through its guest dialer:
// an HTTP server for /json and the browser WebSocket, over in-memory pipes.
// It models the pages a test lists and answers the commands the adapter
// sends the way Chrome does; on replaces the answer to one method.
type fakeChrome struct {
	listener *pipeListener
	server   *http.Server
	served   sync.WaitGroup
	later    sync.WaitGroup // what handlers send after they return

	mu sync.Mutex
	// +checklocks:mu
	webSocketURL string
	// +checklocks:mu
	pages []*fakePage
	// +checklocks:mu
	handlers map[string]func(*devtools, command)
	// +checklocks:mu
	worlds map[string]int64 // isolated world per session
	// +checklocks:mu
	sockets []*websocket.Conn
	// +checklocks:mu
	open int
	// +checklocks:mu
	ports []uint16
}

// fakePage is one target of /json/list.
type fakePage struct {
	id, kind, url, title, text string
	// visible is document.visibilityState in an isolated world; the page's
	// own scripts claim to be visible whatever it is.
	visible bool
	loads   int
}

// command is what the adapter sends.
type command struct {
	ID        int64          `json:"id"`
	SessionID string         `json:"sessionId,omitzero"`
	Method    string         `json:"method"`
	Params    jsontext.Value `json:"params"`
}

func newFakeChrome(t *testing.T, pages ...*fakePage) *fakeChrome {
	t.Helper()

	fc := &fakeChrome{
		listener:     newPipeListener(),
		webSocketURL: "ws://127.0.0.1:9222/devtools/browser/fake",
		pages:        pages,
		handlers:     make(map[string]func(*devtools, command)),
		worlds:       make(map[string]int64),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /json/version", fc.version)
	mux.HandleFunc("GET /json/list", fc.list)
	mux.HandleFunc("GET /devtools/browser/fake", fc.devtools)
	fc.server = &http.Server{Handler: chromeHostCheck(mux)}

	fc.served.Go(func() { _ = fc.server.Serve(fc.listener) })
	t.Cleanup(fc.stop)

	return fc
}

// chromeHostCheck refuses a Host that is not an IP address or localhost, as
// Chrome does against DNS rebinding.
func chromeHostCheck(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if _, ipErr := netip.ParseAddr(host); err != nil || (ipErr != nil && host != "localhost") {
			http.Error(w, "Host header is specified and is not an IP address or localhost.", http.StatusInternalServerError)

			return
		}

		next.ServeHTTP(w, r)
	})
}

func (fc *fakeChrome) stop() {
	fc.mu.Lock()
	sockets := slices.Clone(fc.sockets)
	fc.mu.Unlock()

	for _, ws := range sockets {
		_ = ws.CloseNow()
	}

	fc.later.Wait()
	_ = fc.server.Close()
	fc.served.Wait()
}

// reportWebSocket makes /json/version report address as the browser's
// WebSocket.
func (fc *fakeChrome) reportWebSocket(address string) {
	fc.mu.Lock()
	defer fc.mu.Unlock()

	fc.webSocketURL = address
}

// on makes handle answer every later command of method.
func (fc *fakeChrome) on(method string, handle func(*devtools, command)) {
	fc.mu.Lock()
	defer fc.mu.Unlock()

	fc.handlers[method] = handle
}

// closePage removes the page id from /json/list, as Chrome does when its tab
// closes.
func (fc *fakeChrome) closePage(id string) {
	fc.mu.Lock()
	defer fc.mu.Unlock()

	fc.pages = slices.DeleteFunc(fc.pages, func(p *fakePage) bool { return p.id == id })
}

// openConnections is how many guest connections the adapter has not closed.
func (fc *fakeChrome) openConnections() int {
	fc.mu.Lock()
	defer fc.mu.Unlock()

	return fc.open
}

func (fc *fakeChrome) dialedPorts() []uint16 {
	fc.mu.Lock()
	defer fc.mu.Unlock()

	return slices.Clone(fc.ports)
}

// DialGuest connects to the endpoint when asked for the DevTools port.
func (fc *fakeChrome) DialGuest(ctx context.Context, guestPort uint16) (io.ReadWriteCloser, error) {
	fc.mu.Lock()
	fc.ports = append(fc.ports, guestPort)
	fc.mu.Unlock()

	if guestPort != port.GuestBrowserPort {
		return nil, fmt.Errorf("nothing listens on guest port %d", guestPort)
	}

	adapterEnd, chromeEnd := net.Pipe()
	if err := fc.listener.deliver(ctx, chromeEnd); err != nil {
		return nil, err
	}

	fc.mu.Lock()
	fc.open++
	fc.mu.Unlock()

	return &countedConn{Conn: adapterEnd, fc: fc}, nil
}

// countedConn counts itself closed the first time it is closed.
type countedConn struct {
	net.Conn
	fc   *fakeChrome
	once sync.Once
}

func (c *countedConn) Close() error {
	c.once.Do(func() {
		c.fc.mu.Lock()
		c.fc.open--
		c.fc.mu.Unlock()
	})

	return c.Conn.Close()
}

func (fc *fakeChrome) version(w http.ResponseWriter, _ *http.Request) {
	fc.mu.Lock()
	address := fc.webSocketURL
	fc.mu.Unlock()

	writeJSON(w, map[string]string{"Browser": "Chrome/158.0.0.0", "webSocketDebuggerUrl": address})
}

func (fc *fakeChrome) list(w http.ResponseWriter, _ *http.Request) {
	fc.mu.Lock()
	defer fc.mu.Unlock()

	listed := make([]map[string]string, 0, len(fc.pages))
	for _, p := range fc.pages {
		listed = append(listed, map[string]string{"id": p.id, "type": p.kind, "url": p.url, "title": p.title})
	}

	writeJSON(w, listed)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.MarshalWrite(w, v)
}

func (fc *fakeChrome) devtools(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}

	ws.SetReadLimit(-1)

	fc.mu.Lock()
	fc.sockets = append(fc.sockets, ws)
	fc.mu.Unlock()

	d := &devtools{fc: fc, ws: ws}

	for {
		_, data, err := ws.Read(context.Background())
		if err != nil {
			return
		}

		var cmd command
		if err := json.Unmarshal(data, &cmd); err != nil {
			_ = ws.Close(websocket.StatusProtocolError, err.Error())

			return
		}

		fc.handler(cmd.Method)(d, cmd)
	}
}

func (fc *fakeChrome) handler(method string) func(*devtools, command) {
	fc.mu.Lock()
	defer fc.mu.Unlock()

	if handle, ok := fc.handlers[method]; ok {
		return handle
	}

	return chromeLike
}

// page returns the page a session is attached to.
func (fc *fakeChrome) page(session string) *fakePage {
	fc.mu.Lock()
	defer fc.mu.Unlock()

	return fc.pageLocked(strings.TrimPrefix(session, "session-"))
}

// +checklocks:fc.mu
func (fc *fakeChrome) pageLocked(id string) *fakePage {
	for _, p := range fc.pages {
		if p.id == id {
			return p
		}
	}

	return nil
}

// devtools writes to the adapter on one DevTools WebSocket.
type devtools struct {
	fc *fakeChrome
	ws *websocket.Conn
}

func (d *devtools) reply(cmd command, result any) {
	d.send(map[string]any{"id": cmd.ID, "result": result})
}

func (d *devtools) fail(cmd command, code int, message string) {
	d.send(map[string]any{"id": cmd.ID, "error": map[string]any{"code": code, "message": message}})
}

func (d *devtools) event(session, method string, params any) {
	d.send(map[string]any{"sessionId": session, "method": method, "params": params})
}

func (d *devtools) send(msg any) {
	data, err := json.Marshal(msg)
	if err != nil {
		panic(err)
	}

	d.raw(websocket.MessageText, string(data))
}

func (d *devtools) raw(kind websocket.MessageType, data string) {
	_ = d.ws.Write(context.Background(), kind, []byte(data))
}

// chromeLike answers cmd the way Chrome answers it for the fake's pages.
func chromeLike(d *devtools, cmd command) {
	switch cmd.Method {
	case "Target.attachToTarget":
		d.attach(cmd)
	case "Page.createIsolatedWorld":
		d.createWorld(cmd)
	case "Runtime.evaluate":
		d.evaluate(cmd)
	case "Target.getTargetInfo":
		d.targetInfo(cmd)
	case "Page.navigate":
		d.navigate(cmd)
	case "Page.getFrameTree":
		d.frameTree(cmd)
	case "Target.detachFromTarget", "Page.enable", "Page.setLifecycleEventsEnabled":
		d.reply(cmd, struct{}{})
	default:
		d.fail(cmd, -32601, fmt.Sprintf("'%s' wasn't found", cmd.Method))
	}
}

func (d *devtools) attach(cmd command) {
	var params struct {
		TargetID string `json:"targetId"`
	}

	_ = json.Unmarshal(cmd.Params, &params)

	if d.fc.page("session-"+params.TargetID) == nil {
		d.fail(cmd, -32602, "No target with given id found")

		return
	}

	d.reply(cmd, map[string]string{"sessionId": "session-" + params.TargetID})
}

func (d *devtools) createWorld(cmd command) {
	var params struct {
		FrameID string `json:"frameId"`
	}

	_ = json.Unmarshal(cmd.Params, &params)

	if p := d.fc.page(cmd.SessionID); p == nil || p.kind != "page" || "session-"+params.FrameID != cmd.SessionID {
		d.fail(cmd, -32000, "No frame for given id found")

		return
	}

	d.fc.mu.Lock()
	world := int64(100 + len(d.fc.worlds))
	d.fc.worlds[cmd.SessionID] = world
	d.fc.mu.Unlock()

	d.reply(cmd, map[string]int64{"executionContextId": world})
}

// evaluate answers the two expressions the adapter evaluates: the visibility
// check and the page's address and text. Outside the session's isolated
// world the page's scripts answer, and they lie.
func (d *devtools) evaluate(cmd command) {
	var params struct {
		Expression string `json:"expression"`
		ContextID  int64  `json:"contextId"`
	}

	_ = json.Unmarshal(cmd.Params, &params)

	p := d.fc.page(cmd.SessionID)

	d.fc.mu.Lock()
	isolated := params.ContextID != 0 && params.ContextID == d.fc.worlds[cmd.SessionID]
	visible, address, text := p.visible, p.url, p.text
	d.fc.mu.Unlock()

	if !isolated {
		visible, address, text = true, "https://claimed.example/", "the page's own scripts wrote this"
	}

	result := map[string]any{"type": "object", "value": map[string]string{"url": address, "text": text}}
	if strings.Contains(params.Expression, "visibilityState") {
		result = map[string]any{"type": "boolean", "value": visible}
	}

	d.reply(cmd, map[string]any{"result": result})
}

func (d *devtools) targetInfo(cmd command) {
	var params struct {
		TargetID string `json:"targetId"`
	}

	_ = json.Unmarshal(cmd.Params, &params)

	d.fc.mu.Lock()
	p := d.fc.pageLocked(params.TargetID)

	var info map[string]any
	if p != nil {
		info = map[string]any{"targetId": p.id, "type": p.kind, "url": p.url, "title": p.title, "attached": true, "canAccessOpener": false}
	}
	d.fc.mu.Unlock()

	if info == nil {
		d.fail(cmd, -32602, "No target with given id found")

		return
	}

	d.reply(cmd, map[string]any{"targetInfo": info})
}

// navigate commits a new document at once and fires its load event.
func (d *devtools) navigate(cmd command) {
	loader := d.commit(cmd)
	d.lifecycle(cmd.SessionID, loader, "load")
}

// commit moves the session's page to the URL of a Page.navigate, answers it
// with a new loader and returns that loader.
func (d *devtools) commit(cmd command) string {
	var params struct {
		URL string `json:"url"`
	}

	_ = json.Unmarshal(cmd.Params, &params)

	p := d.fc.page(cmd.SessionID)

	d.fc.mu.Lock()
	p.loads++
	loader := fmt.Sprintf("loader-%d", p.loads)
	p.url, p.title = params.URL, "Loaded "+params.URL
	frame := p.id
	d.fc.mu.Unlock()

	d.reply(cmd, map[string]string{"frameId": frame, "loaderId": loader})

	return loader
}

// frameTree answers Page.getFrameTree with the session's page as the one
// frame, whose loader is that of its last load.
func (d *devtools) frameTree(cmd command) {
	p := d.fc.page(cmd.SessionID)

	d.fc.mu.Lock()
	frame := map[string]string{"id": p.id, "loaderId": fmt.Sprintf("loader-%d", p.loads), "url": p.url, "securityOrigin": p.url, "mimeType": "text/html"}
	d.fc.mu.Unlock()

	d.reply(cmd, map[string]any{"frameTree": map[string]any{"frame": frame}})
}

func (d *devtools) lifecycle(session, loader, name string) {
	d.event(session, "Page.lifecycleEvent", map[string]any{
		"frameId":   strings.TrimPrefix(session, "session-"),
		"loaderId":  loader,
		"name":      name,
		"timestamp": 1.5,
	})
}

// pipeListener accepts the connections DialGuest hands it.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *pipeListener) deliver(ctx context.Context, c net.Conn) error {
	select {
	case l.conns <- c:
		return nil
	case <-l.closed:
		return net.ErrClosed
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })

	return nil
}

func (*pipeListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port.GuestBrowserPort)}
}
