package app

import (
	"slices"
	"sync"
	"time"
)

const (
	maxFailures   = 5
	failureWindow = 15 * time.Minute
	// maxTracked bounds the memory a spray of distinct keys can take.
	maxTracked = 4096
)

// limiter refuses a key once it has failed limit times within
// failureWindow, until the oldest of those failures leaves the window.
//
// It tracks at most maxTracked keys. A key it does not track always gets a
// slot of its own, so no spray of other keys can refuse it: when every slot
// is taken, the newcomer evicts the key whose count is worth least, the one
// with the fewest failures inside the window. A key locked by its failures
// therefore loses its count only once every other slot holds as many, which
// costs a spray limit failures for each of maxTracked keys within one
// window.
type limiter struct {
	mu sync.Mutex
	// limit is how many failures a key may have inside failureWindow.
	// +checklocks:mu
	limit int
	// +checklocks:mu
	failures map[string][]time.Time // oldest first, never empty
}

// try is one admitted attempt. It counts as a failure until succeeded takes
// it back, so concurrent tries cannot overshoot the limit before their
// outcomes are known.
type try struct {
	key string
}

func newLimiter(limit int) *limiter {
	return &limiter{limit: limit, failures: map[string][]time.Time{}}
}

// admit reports whether key may try now, and the try to hand to succeeded.
func (l *limiter) admit(key string) (try, bool) {
	now := time.Now()

	l.mu.Lock()
	defer l.mu.Unlock()

	if _, tracked := l.failures[key]; !tracked && len(l.failures) >= maxTracked {
		delete(l.failures, l.cheapest(now))
	}

	recent, ok := charge(l.failures[key], now, l.limit)
	l.failures[key] = recent

	return try{key: key}, ok
}

// charge drops the failures that left the window and, while fewer than
// limit remain, counts one more at now.
func charge(failures []time.Time, now time.Time, limit int) ([]time.Time, bool) {
	failures = slices.DeleteFunc(failures, func(t time.Time) bool { return now.Sub(t) >= failureWindow })
	if len(failures) >= limit {
		return failures, false
	}

	return append(failures, now), true
}

// succeeded takes t back after its attempt succeeded: its key starts afresh.
func (l *limiter) succeeded(t try) {
	l.mu.Lock()
	defer l.mu.Unlock()

	delete(l.failures, t.key)
}

// cheapest returns the tracked key with the fewest failures inside the
// window, the one whose last failure is oldest among those. It scans every
// key, which a full limiter does once per untracked try: a few thousand
// comparisons, small beside the password hash each try costs.
//
// +checklocks:l.mu
func (l *limiter) cheapest(now time.Time) string {
	var (
		victim string
		fewest = l.limit + 1
		last   time.Time
	)

	for key, times := range l.failures {
		live := 0
		for _, t := range times {
			if now.Sub(t) < failureWindow {
				live++
			}
		}

		latest := times[len(times)-1]

		if live < fewest || live == fewest && latest.Before(last) {
			victim, fewest, last = key, live, latest
		}
	}

	return victim
}
