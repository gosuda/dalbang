//go:build linux

package gvx_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"gosuda.org/dalbang/internal/out/gvx"
)

const cdpPort = 9222

// cdpClient is a raw Chrome DevTools Protocol client for one target.
type cdpClient struct {
	conn *websocket.Conn
	next atomic.Int64
	mu   sync.Mutex
	// +checklocks:mu
	waiting map[int64]chan cdpMessage // nil once the connection is gone
	// +checklocks:mu
	events []cdpMessage
	// +checklocks:mu
	changed chan struct{} // closed and replaced on each event
	reader  sync.WaitGroup
}

type cdpMessage struct {
	ID     int64           `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *cdpError       `json:"error,omitempty"`
}

type cdpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *cdpError) Error() string { return fmt.Sprintf("cdp error %d: %s", e.Code, e.Message) }

var errCDPClosed = errors.New("cdp connection closed")

// guestTransport reaches the guest's CDP port through DialGuest.
func guestTransport(comp *gvx.Computer) *http.Transport {
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			rwc, err := comp.DialGuest(ctx, cdpPort)
			if err != nil {
				return nil, err
			}

			return guestNetConn{rwc}, nil
		},
	}
}

// guestNetConn gives a guest stream the net.Conn shape that net/http wants.
// The stream has no deadlines; the contexts of the callers bound them.
type guestNetConn struct{ io.ReadWriteCloser }

type guestAddr struct{}

func (guestAddr) Network() string { return "gvx" }
func (guestAddr) String() string  { return fmt.Sprintf("guest:%d", cdpPort) }

func (guestNetConn) LocalAddr() net.Addr              { return guestAddr{} }
func (guestNetConn) RemoteAddr() net.Addr             { return guestAddr{} }
func (guestNetConn) SetDeadline(time.Time) error      { return nil }
func (guestNetConn) SetReadDeadline(time.Time) error  { return nil }
func (guestNetConn) SetWriteDeadline(time.Time) error { return nil }

type browserVersion struct {
	Browser   string `json:"Browser"`
	WebSocket string `json:"webSocketDebuggerUrl"`
}

type cdpTarget struct {
	Type      string `json:"type"`
	WebSocket string `json:"webSocketDebuggerUrl"`
}

// cdpGet reads a JSON endpoint of the CDP server. It keeps no idle
// connection: each is a net.dial tunnel, and gvx cannot checkpoint a guest
// while one is open.
func cdpGet(ctx context.Context, comp *gvx.Computer, path string, out any) error {
	tr := guestTransport(comp)
	tr.DisableKeepAlives = true
	hc := &http.Client{Transport: tr}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d%s", cdpPort, path), nil)
	if err != nil {
		return err
	}

	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", path, resp.Status)
	}

	return json.NewDecoder(resp.Body).Decode(out)
}

func cdpVersion(ctx context.Context, comp *gvx.Computer) (browserVersion, error) {
	short, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	var v browserVersion
	err := cdpGet(short, comp, "/json/version", &v)

	return v, err
}

func dialCDP(ctx context.Context, comp *gvx.Computer, url string) (*cdpClient, error) {
	// The upgrade hijacks the connection, so closing the client ends it.
	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPClient: &http.Client{Transport: guestTransport(comp)}})
	if err != nil {
		return nil, err
	}

	conn.SetReadLimit(64 << 20)

	c := &cdpClient{conn: conn, waiting: make(map[int64]chan cdpMessage), changed: make(chan struct{})}
	readCtx := context.WithoutCancel(ctx)
	c.reader.Go(func() { c.read(readCtx) })

	return c, nil
}

func (c *cdpClient) read(ctx context.Context) {
	for {
		_, data, err := c.conn.Read(ctx)
		if err != nil {
			c.fail()
			return
		}

		var m cdpMessage
		if err := json.Unmarshal(data, &m); err != nil {
			c.fail()
			return
		}

		c.deliver(m)
	}
}

func (c *cdpClient) deliver(m cdpMessage) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if m.ID != 0 {
		if ch, ok := c.waiting[m.ID]; ok {
			delete(c.waiting, m.ID)
			ch <- m
		}

		return
	}

	c.events = append(c.events, m)
	close(c.changed)
	c.changed = make(chan struct{})
}

// fail ends every pending call once the connection is gone.
func (c *cdpClient) fail() {
	c.mu.Lock()
	defer c.mu.Unlock()

	for id, ch := range c.waiting {
		delete(c.waiting, id)
		close(ch)
	}

	c.waiting = nil
	close(c.changed)
	c.changed = make(chan struct{})
}

func (c *cdpClient) close() {
	_ = c.conn.Close(websocket.StatusNormalClosure, "")
	c.reader.Wait()
}

func (c *cdpClient) call(ctx context.Context, method string, params, out any) error {
	id := c.next.Add(1)
	reply := make(chan cdpMessage, 1)

	c.mu.Lock()
	if c.waiting == nil {
		c.mu.Unlock()
		return errCDPClosed
	}

	c.waiting[id] = reply
	c.mu.Unlock()

	msg, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	if err != nil {
		return err
	}

	if err := c.conn.Write(ctx, websocket.MessageText, msg); err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}

	select {
	case <-ctx.Done():
		return fmt.Errorf("%s: %w", method, context.Cause(ctx))
	case m, ok := <-reply:
		return decodeReply(method, m, ok, out)
	}
}

func decodeReply(method string, m cdpMessage, ok bool, out any) error {
	if !ok {
		return fmt.Errorf("%s: %w", method, errCDPClosed)
	}

	if m.Error != nil {
		return fmt.Errorf("%s: %w", method, m.Error)
	}

	if out == nil {
		return nil
	}

	return json.Unmarshal(m.Result, out)
}

// mark is the position of the next event, for waitEvent.
func (c *cdpClient) mark() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return len(c.events)
}

// waitEvent returns the params of the first event named method at or after
// from that match accepts.
func (c *cdpClient) waitEvent(ctx context.Context, from int, method string, match func(json.RawMessage) bool) (json.RawMessage, error) {
	for {
		params, found, closed, changed := c.findEvent(from, method, match)

		switch {
		case found:
			return params, nil
		case closed:
			return nil, fmt.Errorf("waiting for %s: %w", method, errCDPClosed)
		}

		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for %s: %w", method, context.Cause(ctx))
		case <-changed:
		}
	}
}

func (c *cdpClient) findEvent(from int, method string, match func(json.RawMessage) bool) (params json.RawMessage, found, closed bool, changed <-chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, m := range c.events[from:] {
		if m.Method == method && match(m.Params) {
			return m.Params, true, false, c.changed
		}
	}

	return nil, false, c.waiting == nil, c.changed
}

// eventsSince returns the events at or after from.
func (c *cdpClient) eventsSince(from int) []cdpMessage {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Clone(c.events[from:])
}

func anyEvent(json.RawMessage) bool { return true }
