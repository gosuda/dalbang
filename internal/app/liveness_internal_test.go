package app

import (
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// TestRevokedSessionCannotBeRevivedByDelayedRefreshBind: a Refresh that
// committed a later expiry but has not bound it yet must not revive a session
// a concurrent SignOut revoked. The revocation's tombstone must outlive the
// old refresh expiry, so the delayed bind finds the session ended.
func TestRevokedSessionCannotBeRevivedByDelayedRefreshBind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lives := newLiveness()
		id := port.SessionID("ses-revived")
		p := port.Principal{SessionID: id}

		start := time.Now()
		lives.bind(id, start.Add(time.Hour))
		refreshed := start.Add(refreshLifetime)

		lives.end(id)

		time.Sleep(2 * time.Hour)
		synctest.Wait()

		lives.bind(id, refreshed)

		if err := lives.check(p); err == nil {
			t.Fatal("a revoked session revived through a delayed refresh bind")
		}
	})
}
