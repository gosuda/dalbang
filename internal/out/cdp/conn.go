package cdp

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/chromedp/cdproto/target"
	"github.com/coder/websocket"
)

// writeTimeout bounds one write to the browser; a write it does not take
// by then ends the connection.
const writeTimeout = 10 * time.Second

// eventBuffer is how many events a subscription holds unread. Its reader
// keeps up, so a subscription that overflows ends instead of stalling the
// connection.
const eventBuffer = 256

// conn is one DevTools WebSocket. It sends commands, hands each reply to the
// command that waits for it, and passes events to their subscribers. One
// reader goroutine reads every message; a message the protocol does not
// allow ends the connection.
type conn struct {
	ws      *websocket.Conn
	reader  sync.WaitGroup
	cleanup sync.WaitGroup // what afterwards started
	done    chan struct{}  // closed once the reader has stopped

	mu sync.Mutex
	// +checklocks:mu
	err error // why the connection ended, nil while it runs
	// +checklocks:mu
	lastID int64
	// +checklocks:mu
	calls map[int64]*pendingCall
	// +checklocks:mu
	subscribers map[*subscriber]struct{}
}

// pendingCall is a command waiting for its reply: arrived closes once reply
// is set.
type pendingCall struct {
	reply   message
	arrived chan struct{}
}

// message is anything the browser sends: a reply, which has an ID, or an
// event, which has a Method.
type message struct {
	ID        int64            `json:"id,omitzero"`
	SessionID target.SessionID `json:"sessionId,omitzero"`
	Method    string           `json:"method,omitzero"`
	Params    jsontext.Value   `json:"params,omitzero"`
	Result    jsontext.Value   `json:"result,omitzero"`
	Error     *commandError    `json:"error,omitzero"`
}

type request struct {
	ID        int64            `json:"id"`
	SessionID target.SessionID `json:"sessionId,omitzero"`
	Method    string           `json:"method"`
	Params    any              `json:"params"`
}

// commandError is the browser's refusal of a command, by its code alone.
// Its message is never kept: whatever answers on the DevTools port writes
// it, and an endpoint that took the browser's place can put a value a fill
// sent it there, which an error would carry to the model.
type commandError struct {
	Code int64 `json:"code"`
}

func (e *commandError) Error() string {
	return fmt.Sprintf("the browser refused the command (code %d)", e.Code)
}

type eventKey struct {
	session target.SessionID
	method  string
}

type subscriber struct {
	key    eventKey
	events chan jsontext.Value
}

// newConn starts reading ws. When ctx ends, the connection closes.
func newConn(ctx context.Context, ws *websocket.Conn) *conn {
	c := &conn{
		ws:          ws,
		done:        make(chan struct{}),
		calls:       make(map[int64]*pendingCall),
		subscribers: make(map[*subscriber]struct{}),
	}

	c.reader.Go(func() { c.read(ctx) })

	return c
}

func (c *conn) read(ctx context.Context) {
	err := c.readMessages(ctx)
	if cause := context.Cause(ctx); cause != nil {
		err = cause
	}

	c.stop(err)
	_ = c.ws.CloseNow()
	close(c.done)
}

func (c *conn) readMessages(ctx context.Context) error {
	for {
		kind, data, err := c.ws.Read(ctx)
		if err != nil {
			return fmt.Errorf("cdp: read: %w", err)
		}

		if kind != websocket.MessageText {
			return fmt.Errorf("%w: a binary message", ErrProtocol)
		}

		var msg message
		if err := json.Unmarshal(data, &msg, decodeOptions); err != nil {
			return fmt.Errorf("%w: %w", ErrProtocol, err)
		}

		if err := c.dispatch(msg); err != nil {
			return err
		}
	}
}

func (c *conn) dispatch(msg message) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	switch {
	case msg.ID != 0:
		return c.deliverReply(msg)
	case msg.Method != "":
		c.publish(msg)

		return nil
	default:
		return fmt.Errorf("%w: a message with neither id nor method", ErrProtocol)
	}
}

// deliverReply hands msg to the call that waits for it. A reply whose call
// has given up is dropped; one to a command never sent is a violation.
//
// +checklocks:c.mu
func (c *conn) deliverReply(msg message) error {
	if msg.ID < 0 || msg.ID > c.lastID {
		return fmt.Errorf("%w: a reply to command %d, which was never sent", ErrProtocol, msg.ID)
	}

	if call, ok := c.calls[msg.ID]; ok {
		delete(c.calls, msg.ID)

		call.reply = msg
		close(call.arrived)
	}

	return nil
}

// publish passes an event to its subscribers. A subscriber whose buffer is
// full is dropped and its channel closed, so the reader never waits.
//
// +checklocks:c.mu
func (c *conn) publish(msg message) {
	key := eventKey{session: msg.SessionID, method: msg.Method}

	for sub := range c.subscribers {
		if sub.key != key {
			continue
		}

		select {
		case sub.events <- msg.Params:
		default:
			delete(c.subscribers, sub)
			close(sub.events)
		}
	}
}

// stop records why the connection ended, the first reason winning, and ends
// every subscription.
func (c *conn) stop(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.err == nil {
		c.err = err
	}

	for sub := range c.subscribers {
		close(sub.events)
	}

	clear(c.subscribers)
}

// failure is why the connection ended, nil while it runs.
func (c *conn) failure() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.err
}

// close ends the connection and waits for the reader.
func (c *conn) close() error {
	c.stop(ErrClosed)

	err := c.ws.CloseNow()
	c.reader.Wait()
	c.cleanup.Wait()

	if errors.Is(err, net.ErrClosed) {
		return nil
	}

	return err
}

// afterwards runs fn on a goroutine of its own, so the call that needs the
// cleanup fn does can return first; close waits for it. Once the connection
// has ended there is nothing left to clean up, and fn does not run.
func (c *conn) afterwards(fn func()) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.err == nil {
		c.cleanup.Go(fn)
	}
}

// expect registers a command about to be sent and returns its id.
func (c *conn) expect() (int64, *pendingCall, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.err != nil {
		return 0, nil, c.err
	}

	c.lastID++
	call := &pendingCall{arrived: make(chan struct{})}
	c.calls[c.lastID] = call

	return c.lastID, call, nil
}

func (c *conn) forget(id int64) {
	c.mu.Lock()
	defer c.mu.Unlock()

	delete(c.calls, id)
}

func (m message) decodeResult(method string, result any) error {
	if m.Error != nil {
		return fmt.Errorf("cdp: %s: %w", method, m.Error)
	}

	if err := json.Unmarshal(m.Result, result, decodeOptions); err != nil {
		return fmt.Errorf("%w: the result of %s: %w", ErrProtocol, method, err)
	}

	return nil
}

// subscribe buffers the events of method in session until cancel. The
// channel closes when the connection ends or the buffer overflows.
func (c *conn) subscribe(session target.SessionID, method string) (events <-chan jsontext.Value, cancel func()) {
	sub := &subscriber{key: eventKey{session: session, method: method}, events: make(chan jsontext.Value, eventBuffer)}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.err != nil {
		close(sub.events)
	} else {
		c.subscribers[sub] = struct{}{}
	}

	return sub.events, func() {
		c.mu.Lock()
		defer c.mu.Unlock()

		delete(c.subscribers, sub)
	}
}

// session is one flat session on a conn: the browser's own, with an empty
// id, or one attached to a page. It is a cdproto cdp.Session, so the typed
// commands of cdproto run on it.
type session struct {
	conn *conn
	id   target.SessionID
}

// Call sends one command and decodes its result into result. ctx bounds the
// wait; a reply that comes after it is dropped.
func (s session) Call(ctx context.Context, method string, params, result any) error {
	// A call whose ctx has ended sends nothing.
	if err := context.Cause(ctx); err != nil {
		return err
	}

	id, call, err := s.conn.expect()
	if err != nil {
		return err
	}

	defer s.conn.forget(id)

	frame, err := json.Marshal(request{ID: id, SessionID: s.id, Method: method, Params: params})
	if err != nil {
		return fmt.Errorf("cdp: encode %s: %w", method, err)
	}

	// The write runs on its own deadline, not ctx: the WebSocket closes the
	// whole connection when a write's context ends, and the calls after
	// this one, such as a cleanup, still need it.
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	err = s.conn.ws.Write(writeCtx, websocket.MessageText, frame)

	cancel()

	if err != nil {
		return errors.Join(s.conn.failure(), fmt.Errorf("cdp: send %s: %w", method, err))
	}

	select {
	case <-call.arrived:
		return call.reply.decodeResult(method, result)
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-s.conn.done:
		return s.conn.failure()
	}
}

func (s session) Subscribe(method string) (events <-chan jsontext.Value, cancel func()) {
	return s.conn.subscribe(s.id, method)
}
