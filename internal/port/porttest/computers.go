package porttest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

func computerOf(owner port.AccountID) func(ctx context.Context, tx port.RepoTx) (port.ComputerRecord, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.ComputerRecord, error) {
		return tx.Computer(ctx, owner)
	}
}

func allComputers(ctx context.Context, tx port.RepoTx) ([]port.ComputerRecord, error) {
	return tx.Computers(ctx)
}

func putComputer(rec port.ComputerRecord) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error {
		return tx.PutComputer(ctx, rec)
	}
}

// failedComputer is a record with every field set: a failure, a detail, a
// checkpoint and held sites, one of them twice as two fills hold it.
func failedComputer(owner port.AccountID) port.ComputerRecord {
	return port.ComputerRecord{
		Owner: owner,
		Status: port.ComputerStatus{
			State:   port.StateFailed,
			Since:   created.Add(time.Minute),
			Detail:  port.DetailColdBootFallback,
			Failure: &port.ComputerFailure{Cause: port.FailedBooting, Fix: "recover it once the disk has room"},
		},
		Checkpoint: "ckpt-" + port.CheckpointRef(owner),
		HeldSites:  []string{"pay.example.com", "shop.example.com", "pay.example.com"},
	}
}

func readyComputer(owner port.AccountID) port.ComputerRecord {
	return port.ComputerRecord{Owner: owner, Status: port.ComputerStatus{State: port.StateReady, Since: created.Add(time.Hour)}}
}

// checkComputerRoundTrip: a record comes back with every field it was put
// with, a failure and held sites and their absence alike, and changing the
// failure or the sites that were put or got afterwards changes nothing
// stored.
func checkComputerRoundTrip(t *testing.T, repo port.Repo) {
	failed := failedComputer(addAccount(t, repo, "acc-ada", "ada@example.com").ID)
	ready := readyComputer(addAccount(t, repo, "acc-bob", "bob@example.com").ID)
	commit(t, repo, putComputer(failed))
	commit(t, repo, putComputer(ready))

	want := failedComputer(failed.Owner)
	failed.Status.Failure.Fix = "changed after the put"
	failed.HeldSites[0] = "changed.example.com"
	got := read(t, repo, computerOf(failed.Owner))
	got.Status.Failure.Fix = "changed after the get"
	got.HeldSites[0] = "changed.example.com"

	equalComputer(t, "failed computer", read(t, repo, computerOf(failed.Owner)), want)
	equalComputer(t, "ready computer", read(t, repo, computerOf(ready.Owner)), ready)
}

// checkComputerPutReplaces: a put replaces the owner's record whole, so a
// recovered computer drops its failure and a woken one its checkpoint.
func checkComputerPutReplaces(t *testing.T, repo port.Repo) {
	owner := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	commit(t, repo, putComputer(failedComputer(owner)))
	commit(t, repo, putComputer(readyComputer(owner)))

	equalComputer(t, "computer after a second put", read(t, repo, computerOf(owner)), readyComputer(owner))
}

// checkComputerMissingIsNotFound: an account that never had a computer has
// no record, whether or not the account is stored.
func checkComputerMissingIsNotFound(t *testing.T, repo port.Repo) {
	owner := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	commit(t, repo, putComputer(readyComputer(owner)))
	addAccount(t, repo, "acc-bob", "bob@example.com")

	failsWith(t, repo, port.ErrNotFound, onlyErr(computerOf("acc-bob")))
	failsWith(t, repo, port.ErrNotFound, onlyErr(computerOf("acc-missing")))
}

// checkComputerNamesStoredAccount: a computer belongs to a stored account,
// so storage refuses one for an account it lacks.
func checkComputerNamesStoredAccount(t *testing.T, repo port.Repo) {
	refused(t, repo, "PutComputer for a missing account", putComputer(readyComputer("acc-missing")))
}

// checkComputersInOwnerOrder: the listing holds every record once, in the
// byte order of Owner whatever the order of the puts, and nothing before
// the first put.
func checkComputersInOwnerOrder(t *testing.T, repo port.Repo) {
	if got := read(t, repo, allComputers); len(got) != 0 {
		t.Errorf("computers of a new repo = %+v, want none", got)
	}

	var want []port.ComputerRecord
	for _, i := range []int{3, 0, 4, 1, 2} {
		addAccount(t, repo, port.AccountID(fmt.Sprintf("acc-%d", i)), fmt.Sprintf("user%d@example.com", i))
	}
	for i := range 5 {
		want = append(want, readyComputer(port.AccountID(fmt.Sprintf("acc-%d", i))))
	}
	for _, i := range []int{3, 0, 4, 1, 2} {
		commit(t, repo, putComputer(want[i]))
	}
	commit(t, repo, putComputer(failedComputer(want[4].Owner)))
	want[4] = failedComputer(want[4].Owner)

	got := read(t, repo, allComputers)
	if len(got) != len(want) {
		t.Fatalf("got %d computers, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		equalComputer(t, fmt.Sprintf("computer %d of the listing", i), got[i], want[i])
	}
}

// equalComputer compares Since in UTC and the failure and the held sites by
// value.
func equalComputer(t *testing.T, what string, got, want port.ComputerRecord) {
	t.Helper()

	type flat struct {
		owner      port.AccountID
		status     port.ComputerStatus
		checkpoint port.CheckpointRef
		failure    port.ComputerFailure
		failed     bool
		sites      string
	}
	flatten := func(r port.ComputerRecord) flat {
		f := flat{owner: r.Owner, status: r.Status, checkpoint: r.Checkpoint, sites: fmt.Sprintf("%q", r.HeldSites)}
		if r.Status.Failure != nil {
			f.failure, f.failed = *r.Status.Failure, true
		}
		f.status.Failure = nil
		f.status.Since = r.Status.Since.UTC()

		return f
	}
	equal(t, what, flatten(got), flatten(want))
}
