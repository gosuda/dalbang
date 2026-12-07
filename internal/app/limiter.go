package app

import (
	"slices"
	"sync"
	"time"
)

const (
	maxFailures   = 5
	failureWindow = 15 * time.Minute
	// maxTracked bounds the memory a spray of distinct emails can take. A
	// full limiter drops the key whose last failure is oldest, so wiping one
	// email's count takes maxTracked fresh failures, each a password check.
	maxTracked = 4096
)

// instanceWide is the one key of a limiter that counts for the whole
// instance.
const instanceWide = ""

// limiter refuses a key once it has failed maxFailures times within
// failureWindow, until the oldest of those failures leaves the window.
type limiter struct {
	mu sync.Mutex
	// +checklocks:mu
	failures map[string][]time.Time // oldest first
}

func newLimiter() *limiter {
	return &limiter{failures: map[string][]time.Time{}}
}

// admit reports whether key may try now. An admitted try counts as a failure
// until forget clears the key, so concurrent tries cannot overshoot the
// limit before their outcomes are known.
func (l *limiter) admit(key string) bool {
	now := time.Now()

	l.mu.Lock()
	defer l.mu.Unlock()

	recent, tracked := l.failures[key]
	recent = slices.DeleteFunc(recent, func(t time.Time) bool { return now.Sub(t) >= failureWindow })

	if len(recent) >= maxFailures {
		l.failures[key] = recent

		return false
	}

	if !tracked {
		l.makeRoom(now)
	}

	l.failures[key] = append(recent, now)

	return true
}

// forget clears key after a success.
func (l *limiter) forget(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	delete(l.failures, key)
}

// makeRoom drops every key whose failures have all left the window and, if
// the limiter is still full, the key whose last failure is oldest.
//
// +checklocks:l.mu
func (l *limiter) makeRoom(now time.Time) {
	if len(l.failures) < maxTracked {
		return
	}

	var (
		oldestKey  string
		oldestLast time.Time
	)

	for key, times := range l.failures {
		last := times[len(times)-1]
		if now.Sub(last) >= failureWindow {
			delete(l.failures, key)

			continue
		}

		if oldestLast.IsZero() || last.Before(oldestLast) {
			oldestKey, oldestLast = key, last
		}
	}

	if len(l.failures) >= maxTracked {
		delete(l.failures, oldestKey)
	}
}
