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

func (l *limiter) tracks(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	_, ok := l.failures[key]

	return ok
}

// spray has n distinct keys fail once each.
func (l *limiter) spray(prefix string, n int) {
	for i := range n {
		l.admit(prefix + strconv.Itoa(i))
	}
}

// TestLimiter_admit_sprayLocksOutNobody: a spray of distinct keys must
// neither grow the limiter past maxTracked nor wipe the count of a key whose
// failures are inside the window, and a key that never failed must still be
// admitted after it: the spray's failures are not its own.
func TestLimiter_admit_sprayLocksOutNobody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLimiter(maxFailures)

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

		for i := range maxFailures {
			if _, ok := l.admit("alice"); !ok {
				t.Fatalf("try %d of a key that never failed was refused after a spray of other keys", i+1)
			}
		}
	})
}

// TestLimiter_admit_fullLimiterEvictsTheCheapestKey: a newcomer to a full
// limiter takes the slot of a key with no failure left in the window first,
// then of the key with the fewest failures in it, the longest idle of those,
// and a success frees its key's slot.
func TestLimiter_admit_fullLimiterEvictsTheCheapestKey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLimiter(maxFailures)

		l.admit("stale")
		time.Sleep(failureWindow)

		l.admit("once")

		for i := range maxTracked - 2 {
			key := "twice-" + strconv.Itoa(i)
			l.admit(key)
			l.admit(key)
		}

		time.Sleep(time.Second)
		l.admit("first-newcomer")

		if l.tracks("stale") || !l.tracks("once") {
			t.Fatalf("the first newcomer evicted another key than the one gone stale")
		}

		l.admit("second-newcomer")

		if l.tracks("once") {
			t.Errorf("the second newcomer kept the key with the fewest failures")
		}

		attempt, _ := l.admit("twice-0")
		l.succeeded(attempt)

		if l.tracks("twice-0") {
			t.Errorf("a success kept its key's count")
		}
	})
}

// TestLimiter_admit_countsToItsOwnLimit: a limiter admits as many tries as
// its limit says inside the window, and one more once the oldest has left
// it.
func TestLimiter_admit_countsToItsOwnLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLimiter(3)

		for i := range 3 {
			if _, ok := l.admit("key"); !ok {
				t.Fatalf("try %d of 3 was refused", i+1)
			}

			time.Sleep(time.Minute)
		}

		if _, ok := l.admit("key"); ok {
			t.Error("a fourth try inside the window was admitted")
		}

		time.Sleep(failureWindow - 3*time.Minute)

		if _, ok := l.admit("key"); !ok {
			t.Error("a try after the first had left the window was refused")
		}
	})
}
