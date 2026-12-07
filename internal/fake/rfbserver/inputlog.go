package rfbserver

import (
	"context"
	"slices"
	"sync"
)

// inputLog records the input messages the client sent, in arrival order, and
// lets a test wait for them.
type inputLog struct {
	mu sync.Mutex
	// +checklocks:mu
	msgs [][]byte
	// +checklocks:mu
	changed chan struct{} // closed and replaced on each message
}

func newInputLog() *inputLog {
	return &inputLog{changed: make(chan struct{})}
}

func (l *inputLog) add(msg []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.msgs = append(l.msgs, msg)

	close(l.changed)
	l.changed = make(chan struct{})
}

func (l *inputLog) view() ([][]byte, <-chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()

	return slices.Clone(l.msgs), l.changed
}

// wait returns every message once at least n have arrived.
func (l *inputLog) wait(ctx context.Context, n int) ([][]byte, error) {
	for {
		msgs, changed := l.view()
		if len(msgs) >= n {
			return msgs, nil
		}

		select {
		case <-changed:
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	}
}
