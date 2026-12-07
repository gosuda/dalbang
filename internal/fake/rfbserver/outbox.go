package rfbserver

import (
	"context"
	"io"
	"sync"
)

// outbox queues what the server sends for the one goroutine that writes the
// stream. The goroutine that reads client messages therefore never waits on a
// write: on an unbuffered stream such as net.Pipe, that wait could deadlock
// against a client that writes a request at the same moment.
type outbox struct {
	mu sync.Mutex
	// +checklocks:mu
	queue [][]byte
	wake  chan struct{} // capacity 1: the queue is not empty
}

func newOutbox() *outbox {
	return &outbox{wake: make(chan struct{}, 1)}
}

// put queues msg behind everything queued before it.
func (o *outbox) put(msg []byte) {
	o.mu.Lock()
	o.queue = append(o.queue, msg)
	o.mu.Unlock()

	select {
	case o.wake <- struct{}{}:
	default:
	}
}

func (o *outbox) take() [][]byte {
	o.mu.Lock()
	defer o.mu.Unlock()

	queued := o.queue
	o.queue = nil

	return queued
}

// run writes the queue to w in order until ctx ends or a write fails.
func (o *outbox) run(ctx context.Context, w io.Writer) {
	for {
		select {
		case <-o.wake:
			if o.flush(w) != nil {
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

func (o *outbox) flush(w io.Writer) error {
	for _, msg := range o.take() {
		if _, err := w.Write(msg); err != nil {
			return err
		}
	}

	return nil
}
