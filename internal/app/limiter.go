package app

import (
	"slices"
	"sync"
	"time"
)

const (
	maxFailures   = 5
	failureWindow = 15 * time.Minute
	// maxTracked bounds the memory a spray of distinct emails can take.
	maxTracked = 4096
)

// instanceWide is the one key of a limiter that counts for the whole
// instance.
const instanceWide = ""

// limiter refuses a key once it has failed maxFailures times within
// failureWindow, until the oldest of those failures leaves the window.
//
// It tracks at most maxTracked keys and drops a key only once all its
// failures have left the window, since dropping a live key would wipe its
// count. While every slot holds a live key, the keys it does not track share
// one budget, refused the same way once maxFailures tries are inside the
// window. A spray of fresh emails therefore buys at most maxFailures guesses
// per window, however many emails it uses.
type limiter struct {
	mu sync.Mutex
	// +checklocks:mu
	failures map[string][]time.Time // oldest first
	// +checklocks:mu
	shared []time.Time // oldest first
	// +checklocks:mu
	sweepAt time.Time // no tracked key goes stale before this
}

// try is one admitted attempt. It counts as a failure until succeeded takes
// it back, so concurrent tries cannot overshoot the limit before their
// outcomes are known.
type try struct {
	key    string
	shared bool
	at     time.Time
}

func newLimiter() *limiter {
	return &limiter{failures: map[string][]time.Time{}}
}

// admit reports whether key may try now, and the try to hand to succeeded.
func (l *limiter) admit(key string) (try, bool) {
	now := time.Now()

	l.mu.Lock()
	defer l.mu.Unlock()

	if _, tracked := l.failures[key]; !tracked && len(l.failures) >= maxTracked {
		l.dropStale(now)
	}

	if _, tracked := l.failures[key]; tracked || len(l.failures) < maxTracked {
		recent, ok := charge(l.failures[key], now)
		l.failures[key] = recent

		return try{key: key, at: now}, ok
	}

	recent, ok := charge(l.shared, now)
	l.shared = recent

	return try{key: key, shared: true, at: now}, ok
}

// charge drops the failures that left the window and, while fewer than
// maxFailures remain, counts one more at now.
func charge(failures []time.Time, now time.Time) ([]time.Time, bool) {
	failures = slices.DeleteFunc(failures, func(t time.Time) bool { return now.Sub(t) >= failureWindow })
	if len(failures) >= maxFailures {
		return failures, false
	}

	return append(failures, now), true
}

// succeeded takes t back after its attempt succeeded: its key starts afresh,
// and a try on the shared budget returns to it.
func (l *limiter) succeeded(t try) {
	l.mu.Lock()
	defer l.mu.Unlock()

	delete(l.failures, t.key)

	if !t.shared {
		return
	}

	if i := slices.IndexFunc(l.shared, t.at.Equal); i >= 0 {
		l.shared = slices.Delete(l.shared, i, i+1)
	}
}

// dropStale forgets every key whose failures have all left the window. It
// returns at once before sweepAt, the earliest time a key can go stale, so a
// full limiter under a spray does not scan every key on every try.
//
// +checklocks:l.mu
func (l *limiter) dropStale(now time.Time) {
	if now.Before(l.sweepAt) {
		return
	}

	var next time.Time

	for key, times := range l.failures {
		stale := times[len(times)-1].Add(failureWindow)
		if !now.Before(stale) {
			delete(l.failures, key)

			continue
		}

		if next.IsZero() || stale.Before(next) {
			next = stale
		}
	}

	l.sweepAt = next
}
