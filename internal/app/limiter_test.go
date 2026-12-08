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

// spray has n distinct keys fail once each.
func (l *limiter) spray(prefix string, n int) {
	for i := range n {
		l.admit(prefix + strconv.Itoa(i))
	}
}

// TestLimiter_admit_sprayKeepsLockedKeys: a spray of distinct keys must
// neither grow the limiter past maxTracked nor wipe the count of a key whose
// failures are inside the window, and the keys it cannot track must not get
// more than maxFailures tries between them.
func TestLimiter_admit_sprayKeepsLockedKeys(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLimiter()

		for range maxFailures {
			l.admit("victim")
		}

		time.Sleep(time.Second)
		l.spray("spray-", 2*maxTracked)

		if n := l.tracked(); n != maxTracked {
			t.Errorf("limiter tracks %d keys after a spray, want %d", n, maxTracked)
		}

		if _, ok := l.admit("victim"); ok {
			t.Errorf("a spray of fresh keys freed a key locked inside its window")
		}

		if _, ok := l.admit("fresh"); ok {
			t.Errorf("a fresh key was admitted after the spray spent the shared budget")
		}
	})
}

// TestLimiter_admit_sharedBudget: while every slot holds a live key, new keys
// share maxFailures tries per window, and a success gives its try back. Once
// the window passes, the stale keys give up their slots.
func TestLimiter_admit_sharedBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLimiter()
		l.spray("live-", maxTracked)

		var shared []try

		for i := range maxFailures {
			attempt, ok := l.admit("shared-" + strconv.Itoa(i))
			if !ok {
				t.Fatalf("shared try %d refused within the budget", i)
			}

			shared = append(shared, attempt)
		}

		if _, ok := l.admit("one-too-many"); ok {
			t.Errorf("the shared budget admitted a try past maxFailures")
		}

		l.succeeded(shared[0])

		if _, ok := l.admit("after-a-success"); !ok {
			t.Errorf("a success did not give its try back to the shared budget")
		}

		time.Sleep(failureWindow)
		l.admit("after-the-window")

		if n := l.tracked(); n != 1 {
			t.Errorf("limiter tracks %d keys once every other key went stale, want 1", n)
		}
	})
}
