package rfb

import (
	"bufio"
	"context"
	"fmt"
	"image"
	"io"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"
)

const (
	readBuffer   = 1 << 16
	writeTimeout = 10 * time.Second
)

// Client is a connection to an RFB server. Its methods are safe for
// concurrent use. One reader goroutine decodes everything the server sends;
// it ends when the stream fails or closes.
type Client struct {
	rwc     io.ReadWriteCloser
	br      *bufio.Reader // read by the handshake, then only by the reader goroutine
	onEvent func(Event)
	name    string
	fb      frame
	zrle    zrleStream // reader goroutine only
	scratch []byte     // reader goroutine only

	// wmu is held by the one sender of a message on the stream. A sender
	// waiting for it gives up once the stream is closed, which stopped
	// marks.
	wmu     *semaphore.Weighted
	stopped context.Context
	stop    context.CancelFunc

	wg        sync.WaitGroup
	closeOnce sync.Once
	closeErr  error
	stopCtx   func() bool
	done      chan struct{}

	mu sync.Mutex
	// +checklocks:mu
	err error
	// +checklocks:mu
	cursor Cursor
	// +checklocks:mu
	gen uint64 // counts server activity, for Settle
	// +checklocks:mu
	tick chan struct{} // closed and replaced on each activity
	// +checklocks:mu
	updating bool // a FramebufferUpdate is being read
}

// Connect runs the handshake over rwc and starts the reader goroutine. The
// Client owns rwc from here on, and Connect closes it on failure. Cancelling
// ctx closes rwc, so a blocked read returns; that stops the Client with the
// cause of ctx as its Err.
func Connect(ctx context.Context, rwc io.ReadWriteCloser, cfg Config) (*Client, error) {
	c := &Client{
		rwc:     rwc,
		br:      bufio.NewReaderSize(rwc, readBuffer),
		onEvent: cfg.OnEvent,
		done:    make(chan struct{}),
		tick:    make(chan struct{}),
		wmu:     semaphore.NewWeighted(1),
	}
	c.stopped, c.stop = context.WithCancel(context.WithoutCancel(ctx))

	c.stopCtx = context.AfterFunc(ctx, func() { c.abort(context.Cause(ctx)) })

	encodings, err := cfg.encodings()
	if err == nil {
		err = c.handshake(cfg.Password, encodings)
	}

	if err != nil {
		c.stopCtx()
		c.shutdown()

		if cause := context.Cause(ctx); cause != nil {
			err = fmt.Errorf("rfb: connect: %w", cause)
		}

		return nil, err
	}

	c.wg.Go(c.run)

	return c, nil
}

// Name is the desktop name the server reported in ServerInit.
func (c *Client) Name() string { return c.name }

// Done is closed once the reader goroutine has stopped.
func (c *Client) Done() <-chan struct{} { return c.done }

// Err is why the Client stopped: a stream error, ErrProtocol or ErrAuth
// wrapped, the cause of the context, or ErrClosed. It is nil while running.
// The stream error is the first one the reader meets: io.EOF when the server
// hangs up while the Client waits for it, and the error of the write when the
// server is gone before the Client has sent its request for the next update.
// The write of Key, Pointer or ClientCutText fails only its caller.
func (c *Client) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.err
}

// Close stops the Client, closes the stream and waits for the reader
// goroutine, so no OnEvent runs after it returns. It is safe to call twice.
func (c *Client) Close() error {
	c.abort(ErrClosed)
	c.wg.Wait()

	return c.closeErr
}

// Snapshot returns a copy of the frame.
func (c *Client) Snapshot() *image.RGBA { return c.fb.snapshot() }

// Cursor returns the latest pointer shape, or the zero Cursor before the
// server sent one.
func (c *Client) Cursor() Cursor {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.cursor
}

func (c *Client) run() {
	c.fail(c.serve())
	c.shutdown()
	c.stopCtx()
	close(c.done)
}

func (c *Client) serve() error {
	for {
		kind, err := c.br.ReadByte()
		if err != nil {
			return err
		}

		if err := c.message(kind); err != nil {
			return err
		}
	}
}

func (c *Client) message(kind byte) error {
	switch kind {
	case serverFramebufferUpdate:
		return c.readUpdate()
	case serverSetColourMapEntries:
		return c.skipColourMap()
	case serverBell:
		c.emit(Bell{})

		return nil
	case serverCutText:
		return c.readCutText()
	default:
		return fmt.Errorf("%w: server message type %d", ErrProtocol, kind)
	}
}

func (c *Client) emit(ev Event) {
	if c.onEvent != nil {
		c.onEvent(ev)
	}
}

// fail records why the Client stopped; the first reason wins.
func (c *Client) fail(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.err == nil {
		c.err = err
	}
}

// abort stops the Client for cause and closes the stream.
func (c *Client) abort(cause error) {
	c.fail(cause)
	c.shutdown()
}

func (c *Client) shutdown() {
	c.closeOnce.Do(func() {
		c.closeErr = c.rwc.Close()
		c.stop()
	})
}

// send writes one whole message, so concurrent senders never interleave. A
// message the server has not taken within writeTimeout, its wait for the
// stream included, stops the Client: the server has stopped reading, and a
// message cut short would leave the stream out of step.
func (c *Client) send(b []byte) error {
	stall := time.AfterFunc(writeTimeout, func() {
		c.abort(fmt.Errorf("rfb: the server took no data for %v: %w", writeTimeout, ErrStalled))
	})
	defer stall.Stop()

	if err := c.wmu.Acquire(c.stopped, 1); err != nil {
		return c.Err()
	}
	defer c.wmu.Release(1)

	_, err := c.rwc.Write(b)
	if err != nil && !stall.Stop() {
		return c.Err()
	}

	return err
}
