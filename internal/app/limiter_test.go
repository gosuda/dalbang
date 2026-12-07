package app

import (
	"strconv"
	"testing"
	"testing/synctest"
	"time"
)

func (l *limiter) tracked() int {
	l.mu.Lock()
	defer l.mu.Unlock()

	return len(l.failures)
}

// TestLimiter_admit_bounded: a spray of distinct emails must not grow the
// limiter past maxTracked. When it is full, keys whose failures have all
// left the window go first, and then the key whose last failure is oldest.
func TestLimiter_admit_bounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLimiter()

		for range maxFailures {
			l.admit("victim")
		}

		time.Sleep(time.Second)

		for i := range maxTracked {
			l.admit(strconv.Itoa(i))
		}

		if n := l.tracked(); n != maxTracked {
			t.Fatalf("limiter tracks %d keys after a spray, want %d", n, maxTracked)
		}

		if !l.admit("victim") {
			t.Errorf("the key with the oldest last failure is still tracked")
		}

		time.Sleep(failureWindow)
		l.admit("late")

		if n := l.tracked(); n != 1 {
			t.Errorf("limiter tracks %d keys once every other key's failures left the window, want 1", n)
		}
	})
}
