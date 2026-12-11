package porttest

import (
	"context"
	"errors"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

type sessionLookup = func(ctx context.Context, tx port.RepoTx) (port.SessionRecord, error)

func byAccess(h port.TokenHash) sessionLookup {
	return func(ctx context.Context, tx port.RepoTx) (port.SessionRecord, error) {
		return tx.SessionByAccess(ctx, h)
	}
}

func byID(id port.SessionID) sessionLookup {
	return func(ctx context.Context, tx port.RepoTx) (port.SessionRecord, error) {
		return tx.Session(ctx, id)
	}
}

func byRefresh(h port.TokenHash) sessionLookup {
	return func(ctx context.Context, tx port.RepoTx) (port.SessionRecord, error) {
		return tx.SessionByRefresh(ctx, h)
	}
}

// checkSessionsByTokenHashes: a session is found by its ID and by the hash
// of either of its tokens, and an unknown ID or hash finds nothing.
func checkSessionsByTokenHashes(t *testing.T, repo port.Repo) {
	s := addSession(t, repo)

	equalSession(t, "session by access hash", read(t, repo, byAccess(s.Current.AccessHash)), s)
	equalSession(t, "session by refresh hash", read(t, repo, byRefresh(s.Current.RefreshHash)), s)
	equalSession(t, "session by ID", read(t, repo, byID(s.ID)), s)

	failsWith(t, repo, port.ErrNotFound, onlyErr(byAccess(newHash())))
	failsWith(t, repo, port.ErrNotFound, onlyErr(byRefresh(newHash())))
	failsWith(t, repo, port.ErrNotFound, onlyErr(byID("ses-missing")))
}

// checkSessionConflicts: a session ID and each token hash belong to one
// session only, or one token would act for two sessions. A taken ID is a
// conflict for a missing account too. A refresh hash stays taken after
// rotation, or reuse detection could find the wrong session. A rotation
// counts taken hashes as CreateSession does, the session's own current ones
// included, and a refused one changes nothing.
func checkSessionConflicts(t *testing.T, repo port.Repo) {
	s := addSession(t, repo)
	retired := s.Current.RefreshHash
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.RotateSession(ctx, s.ID, newHashes())
	})
	current := read(t, repo, byRefresh(retired)).Current

	sameID := newSession(s.ID, s.AccountID)
	sameIDMissingAccount := newSession(s.ID, "acc-missing")
	sameAccess := newSession("ses-access", s.AccountID)
	sameAccess.Current.AccessHash = current.AccessHash
	sameRefresh := newSession("ses-refresh", s.AccountID)
	sameRefresh.Current.RefreshHash = current.RefreshHash
	retiredRefresh := newSession("ses-retired", s.AccountID)
	retiredRefresh.Current.RefreshHash = retired

	for _, c := range []port.SessionRecord{sameID, sameIDMissingAccount, sameAccess, sameRefresh, retiredRefresh} {
		failsWith(t, repo, port.ErrConflict, func(ctx context.Context, tx port.RepoTx) error {
			return tx.CreateSession(ctx, c)
		})
	}

	other := newSession("ses-other", s.AccountID)
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateSession(ctx, other)
	})
	for _, taken := range []func(*port.SessionHashes){
		func(next *port.SessionHashes) { next.AccessHash = current.AccessHash },
		func(next *port.SessionHashes) { next.AccessHash = other.Current.AccessHash },
		func(next *port.SessionHashes) { next.RefreshHash = current.RefreshHash },
		func(next *port.SessionHashes) { next.RefreshHash = retired },
		func(next *port.SessionHashes) { next.RefreshHash = other.Current.RefreshHash },
	} {
		next := newHashes()
		taken(&next)
		var rotateErr error
		commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
			rotateErr = tx.RotateSession(ctx, other.ID, next)

			return nil
		})
		if !errors.Is(rotateErr, port.ErrConflict) {
			t.Errorf("RotateSession onto a taken hash: error %v, want %v", rotateErr, port.ErrConflict)
		}
		equalSession(t, "session after a refused rotation", read(t, repo, byAccess(other.Current.AccessHash)), other)
	}
}

// checkSessionNamesStoredAccount: a session names a stored account, so
// storage refuses one for an account it lacks.
func checkSessionNamesStoredAccount(t *testing.T, repo port.Repo) {
	refused(t, repo, "CreateSession for a missing account", func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateSession(ctx, newSession("ses-orphan", "acc-missing"))
	})
}

// checkRotationKeepsRefreshHistory: rotation retires the old access hash at
// once, while every refresh hash the session ever had still finds it with
// its current hashes, so a replayed refresh token is caught.
func checkRotationKeepsRefreshHistory(t *testing.T, repo port.Repo) {
	s := addSession(t, repo)
	first, latest := newHashes(), newHashes()
	for _, next := range []port.SessionHashes{first, latest} {
		commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
			return tx.RotateSession(ctx, s.ID, next)
		})
	}

	want := s
	want.Current = latest
	equalSession(t, "session by latest access hash", read(t, repo, byAccess(latest.AccessHash)), want)
	for _, old := range []port.TokenHash{s.Current.AccessHash, first.AccessHash} {
		failsWith(t, repo, port.ErrNotFound, onlyErr(byAccess(old)))
	}
	for _, h := range []port.TokenHash{s.Current.RefreshHash, first.RefreshHash, latest.RefreshHash} {
		equalSession(t, "session by a refresh hash it had", read(t, repo, byRefresh(h)), want)
	}

	failsWith(t, repo, port.ErrNotFound, func(ctx context.Context, tx port.RepoTx) error {
		return tx.RotateSession(ctx, "ses-missing", newHashes())
	})
}

// checkRevokedSessionsStayFindable: a revoked session is still found by its
// tokens, marked revoked, so its tokens are refused rather than unknown, and
// it cannot be revoked twice, so it gets one revocation event.
func checkRevokedSessionsStayFindable(t *testing.T, repo port.Repo) {
	s := addSession(t, repo)
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.RevokeSession(ctx, s.ID)
	})

	want := s
	want.Revoked = true
	equalSession(t, "revoked session by access hash", read(t, repo, byAccess(s.Current.AccessHash)), want)
	equalSession(t, "revoked session by refresh hash", read(t, repo, byRefresh(s.Current.RefreshHash)), want)

	failsWith(t, repo, port.ErrConflict, func(ctx context.Context, tx port.RepoTx) error {
		return tx.RevokeSession(ctx, s.ID)
	})
	failsWith(t, repo, port.ErrNotFound, func(ctx context.Context, tx port.RepoTx) error {
		return tx.RevokeSession(ctx, "ses-missing")
	})
}

// checkReuseRevocationKept: on refresh-token reuse the use case revokes the
// session, returns nil from fn so the revocation commits, and fails after
// Tx. The revocation must stand.
func checkReuseRevocationKept(t *testing.T, repo port.Repo) {
	s := addSession(t, repo)
	next := newHashes()
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.RotateSession(ctx, s.ID, next)
	})

	errReuse := errors.New("refresh token reused")
	var refreshErr error
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		found, err := tx.SessionByRefresh(ctx, s.Current.RefreshHash)
		if err != nil {
			return err
		}
		if found.Current.RefreshHash == s.Current.RefreshHash {
			return nil
		}
		refreshErr = errReuse

		return tx.RevokeSession(ctx, found.ID)
	})

	if !errors.Is(refreshErr, errReuse) {
		t.Fatal("a rotated-away refresh hash found the session with that hash still current")
	}
	if !read(t, repo, byAccess(next.AccessHash)).Revoked {
		t.Error("the revocation on refresh-token reuse did not stand")
	}
}
