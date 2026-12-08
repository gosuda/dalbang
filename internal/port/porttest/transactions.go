package porttest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

func checkReady(t *testing.T, repo port.Repo) {
	if err := repo.Ready(t.Context()); err != nil {
		t.Errorf("Ready of a new repo: %v", err)
	}
}

// writesToEveryTable commits a row of each kind and returns writes that add
// a row of each kind and change each committed one, with a check that a
// transaction holding those writes left no trace once it failed.
func writesToEveryTable(t *testing.T, repo port.Repo) (writes txFunc, leftNoTrace func()) {
	t.Helper()

	session, invite := addSession(t, repo), addInvite(t, repo)
	setup, event, computer := newHash(), newEvent("evt-kept", `{}`), readyComputer(session.AccountID)
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return errors.Join(tx.PutSetupToken(ctx, setup), tx.AppendEvents(ctx, event), tx.PutComputer(ctx, computer))
	})

	account := newAccount("acc-new", "new@example.com")
	addedSession := newSession("ses-new", account.ID)
	addedInvite := newInvite("inv-new", account.ID, "")
	rotation := newHashes()
	agentWrites, agentLeftNoTrace := writesToAgentTables(t, repo, session.AccountID, account.ID)
	writes = func(ctx context.Context, tx port.RepoTx) error {
		return errors.Join(
			tx.PutSetupToken(ctx, newHash()),
			tx.CreateAccount(ctx, account, newPasswordHash()),
			tx.CreateSession(ctx, addedSession),
			tx.CreateInvite(ctx, addedInvite),
			tx.AppendEvents(ctx, newEvent("evt-new", `{}`)),
			tx.RotateSession(ctx, session.ID, rotation),
			tx.RevokeSession(ctx, session.ID),
			tx.AcceptInvite(ctx, invite.ID),
			tx.PutComputer(ctx, failedComputer(computer.Owner)),
			tx.PutComputer(ctx, readyComputer(account.ID)),
			agentWrites(ctx, tx),
		)
	}

	leftNoTrace = func() {
		t.Helper()

		freedStorage(t, repo)
		equal(t, "setup token", read(t, repo, setupToken), setup)
		equalSession(t, "session the failed transaction rotated and revoked", read(t, repo, byAccess(session.Current.AccessHash)), session)
		equalInvite(t, "invite the failed transaction accepted", read(t, repo, inviteByCode(invite.CodeHash)), invite)
		sameEvents(t, read(t, repo, events(0, 10)), []port.Event{event})
		failsWith(t, repo, port.ErrNotFound, onlyErr(accountByID(account.ID)))
		failsWith(t, repo, port.ErrNotFound, onlyErr(accountByEmail(account.Email)))
		failsWith(t, repo, port.ErrNotFound, onlyErr(byAccess(addedSession.Current.AccessHash)))
		failsWith(t, repo, port.ErrNotFound, onlyErr(byRefresh(addedSession.Current.RefreshHash)))
		failsWith(t, repo, port.ErrNotFound, onlyErr(byAccess(rotation.AccessHash)))
		failsWith(t, repo, port.ErrNotFound, onlyErr(byRefresh(rotation.RefreshHash)))
		failsWith(t, repo, port.ErrNotFound, onlyErr(inviteByCode(addedInvite.CodeHash)))
		equalComputer(t, "computer the failed transaction replaced", read(t, repo, computerOf(computer.Owner)), computer)
		failsWith(t, repo, port.ErrNotFound, onlyErr(computerOf(account.ID)))
		agentLeftNoTrace()

		// Every key the failed transaction took is free again.
		commit(t, repo, writes)
	}

	return writes, leftNoTrace
}

// freedStorage stops the test unless a transaction can run after a failed
// one. A failed transaction that storage never ended keeps holding it, and
// without a deadline the next Tx would wait for it until the test binary
// times out.
func freedStorage(t *testing.T, repo port.Repo) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := repo.Tx(ctx, func(context.Context, port.RepoTx) error { return nil }); err != nil {
		t.Fatalf("Tx after the failed transaction: %v; the failed transaction still holds storage", err)
	}
}

// checkRollbackOnError: fn runs once, and its error rolls back every write
// it made and comes back from Tx unchanged, so a use case can match on it.
func checkRollbackOnError(t *testing.T, repo port.Repo) {
	writes, leftNoTrace := writesToEveryTable(t, repo)
	errAbort := errors.New("abort")
	calls := 0
	var writeErr error
	err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		calls++
		if writeErr = writes(ctx, tx); writeErr != nil {
			return writeErr
		}

		return errAbort
	})

	if writeErr != nil {
		t.Fatalf("writes before the error: %v", writeErr)
	}
	if !errors.Is(err, errAbort) || err.Error() != errAbort.Error() {
		t.Errorf("Tx error = %v, want fn's error unchanged", err)
	}
	if calls != 1 {
		t.Errorf("Tx ran fn %d times, want once", calls)
	}
	leftNoTrace()
}

// checkRollbackOnPanic: a panic in fn rolls back every write it made and
// goes on past Tx, and the repo keeps serving.
func checkRollbackOnPanic(t *testing.T, repo port.Repo) {
	writes, leftNoTrace := writesToEveryTable(t, repo)
	type abort struct{}
	var writeErr error
	got := recovered(func() {
		_ = repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
			if writeErr = writes(ctx, tx); writeErr != nil {
				return writeErr
			}
			panic(abort{})
		})
	})

	if writeErr != nil {
		t.Fatalf("writes before the panic: %v", writeErr)
	}
	if got != (abort{}) {
		t.Errorf("recovered %v, want the panic of fn", got)
	}
	leftNoTrace()
}

// checkCodedFailureChangesNothing: a method that fails with a port error
// leaves no part of its write behind, and fn may go on and commit.
func checkCodedFailureChangesNothing(t *testing.T, repo port.Repo) {
	s := addSession(t, repo)
	other := newSession("ses-other", s.AccountID)
	kept := newEvent("evt-kept", `{}`)
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		if err := tx.CreateSession(ctx, other); err != nil {
			return err
		}

		return tx.AppendEvents(ctx, kept)
	})

	var rotateErr, appendErr error
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		next := newHashes()
		next.RefreshHash = other.Current.RefreshHash
		rotateErr = tx.RotateSession(ctx, s.ID, next)
		appendErr = tx.AppendEvents(ctx, newEvent("evt-new", `{}`), kept)

		return nil
	})

	if !errors.Is(rotateErr, port.ErrConflict) || !errors.Is(appendErr, port.ErrConflict) {
		t.Fatalf("RotateSession onto a taken refresh hash: %v; AppendEvents with a taken ID: %v; want %v for both",
			rotateErr, appendErr, port.ErrConflict)
	}
	equalSession(t, "session after the failed rotation", read(t, repo, byRefresh(s.Current.RefreshHash)), s)
	sameEvents(t, read(t, repo, events(0, 10)), []port.Event{kept})
}

// checkTxWaitEndsWithContext: a Tx that waits behind a running transaction
// gives up when its ctx ends, with ErrUnavailable and without running fn, so
// a caller's deadline holds while storage is busy.
func checkTxWaitEndsWithContext(t *testing.T, repo port.Repo) {
	var wg sync.WaitGroup
	defer wg.Wait()

	running, release := make(chan struct{}), make(chan struct{})
	holder := make(chan error, 1)

	wg.Go(func() {
		holder <- repo.Tx(t.Context(), func(context.Context, port.RepoTx) error {
			close(running)
			<-release

			return nil
		})
	})

	select {
	case <-running:
	case err := <-holder:
		t.Fatalf("Tx to hold storage: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	ranFn := false
	waiter := make(chan error, 1)

	wg.Go(func() {
		waiter <- repo.Tx(ctx, func(context.Context, port.RepoTx) error {
			ranFn = true

			return nil
		})
	})

	// Storage that ignores ctx would wait for the holder for good; releasing
	// the holder after a bound turns that hang into a failure.
	var err error
	select {
	case err = <-waiter:
		close(release)
	case <-time.After(5 * time.Second):
		close(release)
		err = <-waiter
	}

	if holdErr := <-holder; holdErr != nil {
		t.Errorf("Tx that held storage: %v", holdErr)
	}
	if !errors.Is(err, port.ErrUnavailable) || ranFn {
		t.Errorf("Tx waiting behind a running transaction once its ctx ended: error %v, ran fn %t; want %v without running fn",
			err, ranFn, port.ErrUnavailable)
	}
}

// checkTxDeadAfterReturn: a transaction that escapes fn cannot write once
// Tx has returned.
func checkTxDeadAfterReturn(t *testing.T, repo port.Repo) {
	var escaped port.RepoTx
	commit(t, repo, func(_ context.Context, tx port.RepoTx) error {
		escaped = tx

		return nil
	})

	if err := escaped.PutSetupToken(t.Context(), newHash()); err == nil {
		t.Error("PutSetupToken on a transaction whose Tx returned succeeded")
	}
	failsWith(t, repo, port.ErrNotFound, onlyErr(setupToken))
}

func recovered(f func()) (v any) {
	defer func() { v = recover() }()
	f()

	return nil
}

const racers = 8

// race runs fn(i) for racers transactions at once, as parallel subtests,
// and returns their errors once all have ended. A first round of reads opens
// the connections a repo may pool, so the racers start together instead of
// one connection setup apart.
func race(t *testing.T, repo port.Repo, fn func(i int) txFunc) []error {
	t.Helper()

	readEvents := onlyErr(events(0, 1))
	for i, err := range inParallel(t, repo, "warmup", func(int) txFunc { return readEvents }) {
		if err != nil {
			t.Fatalf("warm-up read %d: %v", i, err)
		}
	}

	return inParallel(t, repo, "racers", fn)
}

func inParallel(t *testing.T, repo port.Repo, name string, fn func(i int) txFunc) []error {
	t.Helper()

	errs := make([]error, racers)
	t.Run(name, func(t *testing.T) {
		for i := range racers {
			t.Run(fmt.Sprintf("%s%d", name, i), func(t *testing.T) {
				t.Parallel()
				errs[i] = repo.Tx(t.Context(), fn(i))
			})
		}
	})

	return errs
}

// oneWins checks that exactly one racer succeeded and every other failed
// with lost, and returns the winner.
func oneWins(t *testing.T, errs []error, lost error) int {
	t.Helper()

	winner := -1
	for i, err := range errs {
		switch {
		case err == nil && winner < 0:
			winner = i
		case err == nil:
			t.Errorf("racers %d and %d both succeeded", winner, i)
		case !errors.Is(err, lost):
			t.Errorf("racer %d: error %v, want %v", i, err, lost)
		}
	}
	if winner < 0 {
		t.Fatal("no racer succeeded")
	}

	return winner
}

func racingAccounts(role string) []port.Account {
	accounts := make([]port.Account, racers)
	for i := range accounts {
		accounts[i] = newAccount(port.AccountID(fmt.Sprintf("acc-%s-%d", role, i)), fmt.Sprintf("%s%d@example.com", role, i))
	}

	return accounts
}

// onlyWinnerStored checks that the winner's account exists and no loser's
// does, since a losing transaction must roll back whole.
func onlyWinnerStored(t *testing.T, repo port.Repo, accounts []port.Account, winner int) {
	t.Helper()

	for i, a := range accounts {
		err := repo.Tx(t.Context(), onlyErr(accountByID(a.ID)))
		switch {
		case i == winner && err != nil:
			t.Errorf("account of the winning racer: %v", err)
		case i != winner && !errors.Is(err, port.ErrNotFound):
			t.Errorf("account of losing racer %d: error %v, want %v", i, err, port.ErrNotFound)
		}
	}
}

// checkRaceToClaimSetup: racing claims that each read the setup token first
// end as if run one at a time: one claims and makes its admin, and every
// other sees the claim.
func checkRaceToClaimSetup(t *testing.T, repo port.Repo) {
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.PutSetupToken(ctx, newHash())
	})

	admins := racingAccounts("admin")
	hash := newPasswordHash()
	errs := race(t, repo, func(i int) txFunc {
		return func(ctx context.Context, tx port.RepoTx) error {
			if _, err := tx.SetupToken(ctx); err != nil {
				return err
			}
			if err := tx.ClaimSetup(ctx); err != nil {
				return err
			}

			return tx.CreateAccount(ctx, admins[i], hash)
		}
	})

	onlyWinnerStored(t, repo, admins, oneWins(t, errs, port.ErrSetupClaimed))
}

// checkRaceToAcceptInvite: racing acceptances that each read the invite
// first end as if run one at a time: one makes its account, and every other
// sees the invite accepted.
func checkRaceToAcceptInvite(t *testing.T, repo port.Repo) {
	inv := addInvite(t, repo)

	members := racingAccounts("member")
	hash := newPasswordHash()
	errs := race(t, repo, func(i int) txFunc {
		return func(ctx context.Context, tx port.RepoTx) error {
			found, err := tx.InviteByCode(ctx, inv.CodeHash)
			if err != nil {
				return err
			}
			if found.Accepted {
				return port.ErrConflict
			}
			if err := tx.CreateAccount(ctx, members[i], hash); err != nil {
				return err
			}

			return tx.AcceptInvite(ctx, found.ID)
		}
	})

	onlyWinnerStored(t, repo, members, oneWins(t, errs, port.ErrConflict))
}

// checkSerializableReadThenWrite: each racer counts the events and appends
// its count. One at a time, the counts are 0 to racers-1; two transactions
// that read the same state repeat a count, which is a lost update.
func checkSerializableReadThenWrite(t *testing.T, repo port.Repo) {
	errs := race(t, repo, func(i int) txFunc {
		return func(ctx context.Context, tx port.RepoTx) error {
			seen, err := tx.Events(ctx, 0, racers)
			if err != nil {
				return err
			}

			return tx.AppendEvents(ctx, newEvent(port.EventID(fmt.Sprintf("evt-racer-%d", i)), fmt.Sprintf(`{"n": %d}`, len(seen))))
		}
	})
	for i, err := range errs {
		if err != nil {
			t.Errorf("racer %d: %v", i, err)
		}
	}

	counts := map[int]bool{}
	for _, e := range read(t, repo, events(0, racers+1)) {
		var p struct {
			N int `json:"n"`
		}
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatalf("payload %s: %v", e.Payload, err)
		}
		counts[p.N] = true
	}
	if len(counts) != racers {
		t.Errorf("the racers saw %d distinct event counts, want %d: the transactions did not run as if one at a time", len(counts), racers)
	}
}
