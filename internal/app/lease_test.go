package app

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"golang.org/x/sync/semaphore"

	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/port"
)

// TestLeaveReady_overdueLeaseEndsByExpiry: a lease whose heartbeat deadline
// has passed when its computer leaves Ready ended first by expiry, even
// though its expiry timer has not run yet, as it would not while it waits for
// the computer's input. The holder then hears expired, the release is logged as an expiry,
// and leaveReady names no holder, so its caller does not tell the agent of
// the person a second time.
func TestLeaveReady_overdueLeaseEndsByExpiry(t *testing.T) {
	repo := memrepo.New()
	m := newComputers(repo, Computers{Options: port.ComputerOptions{IdleTimeout: time.Hour, LeaseTimeout: time.Second}}, keyring{}).machine("ada")

	life, leave := context.WithCancel(t.Context())
	overdue := &lease{
		id:      "lease-1",
		session: "ses-ada",
		expires: time.Now().Add(-time.Second),
		timer:   time.NewTimer(time.Hour),
		keys:    map[uint32]bool{},
		unbind:  func() bool { return true },
	}

	m.mu.Lock()
	m.run = &running{life: life, leave: leave, input: semaphore.NewWeighted(1), watchers: map[*watcher]struct{}{}}
	m.lease = overdue
	m.mu.Unlock()

	if _, ended := m.leaveReady(t.Context(), leaveNow); ended != nil {
		t.Errorf("leaveReady ended the lease of %q, want the expiry to have ended it", ended.holder())
	}

	m.mu.Lock()
	_, standing := m.held(port.Principal{SessionID: "ses-ada"}, "lease-1")
	m.mu.Unlock()

	if standing != leaseExpired {
		t.Errorf("the lease stands at %d, want leaseExpired (%d)", standing, leaseExpired)
	}

	events := logged(t, repo)

	kinds := make([]port.EventKind, len(events))
	for i, e := range events {
		kinds[i] = e.Kind
	}

	if want := []port.EventKind{port.KindScreenLeaseReleased, port.KindScreenHumanChanged}; !slices.Equal(kinds, want) {
		t.Fatalf("logged %v, want %v", kinds, want)
	}

	var released port.ScreenLeaseReleased
	if err := json.Unmarshal(events[0].Payload, &released); err != nil || released.Reason != port.ReleasedOnExpiry {
		t.Errorf("the release was logged as %s (%v), want %s", released.Reason, err, port.ReleasedOnExpiry)
	}
}

func logged(t *testing.T, repo port.Repo) []port.Event {
	t.Helper()

	var events []port.Event

	err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error

		events, err = tx.Events(ctx, 0, 10)

		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	return events
}
