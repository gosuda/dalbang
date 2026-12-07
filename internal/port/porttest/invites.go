package porttest

import (
	"context"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

func inviteByCode(h port.TokenHash) func(ctx context.Context, tx port.RepoTx) (port.InviteRecord, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.InviteRecord, error) {
		return tx.InviteByCode(ctx, h)
	}
}

// checkInvitesByCode: an invite is found by its code hash, with or without
// an email, and an unknown code finds nothing.
func checkInvitesByCode(t *testing.T, repo port.Repo) {
	named := addInvite(t, repo)
	open := newInvite("inv-open", named.CreatedBy, "")
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateInvite(ctx, open)
	})

	equalInvite(t, "invite naming an email", read(t, repo, inviteByCode(named.CodeHash)), named)
	equalInvite(t, "invite for whoever holds the code", read(t, repo, inviteByCode(open.CodeHash)), open)
	failsWith(t, repo, port.ErrNotFound, onlyErr(inviteByCode(newHash())))
}

// checkInviteConflicts: an invite ID and a code hash belong to one invite
// only, or one code would accept two invites. A taken ID is a conflict from
// a missing account too.
func checkInviteConflicts(t *testing.T, repo port.Repo) {
	inv := addInvite(t, repo)

	sameID := newInvite(inv.ID, inv.CreatedBy, "")
	sameIDMissingAccount := newInvite(inv.ID, "acc-missing", "")
	sameCode := newInvite("inv-code", inv.CreatedBy, "")
	sameCode.CodeHash = inv.CodeHash

	for _, c := range []port.InviteRecord{sameID, sameIDMissingAccount, sameCode} {
		failsWith(t, repo, port.ErrConflict, func(ctx context.Context, tx port.RepoTx) error {
			return tx.CreateInvite(ctx, c)
		})
	}
}

// checkInviteNamesStoredAccount: an invite names the stored account that
// created it, so storage refuses one from an account it lacks.
func checkInviteNamesStoredAccount(t *testing.T, repo port.Repo) {
	refused(t, repo, "CreateInvite from a missing account", func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateInvite(ctx, newInvite("inv-orphan", "acc-missing", ""))
	})
}

// checkInviteAcceptOnce: an accepted invite stays findable, marked
// accepted, and cannot be accepted again.
func checkInviteAcceptOnce(t *testing.T, repo port.Repo) {
	inv := addInvite(t, repo)
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.AcceptInvite(ctx, inv.ID)
	})

	want := inv
	want.Accepted = true
	equalInvite(t, "accepted invite", read(t, repo, inviteByCode(inv.CodeHash)), want)

	failsWith(t, repo, port.ErrConflict, func(ctx context.Context, tx port.RepoTx) error {
		return tx.AcceptInvite(ctx, inv.ID)
	})
	failsWith(t, repo, port.ErrNotFound, func(ctx context.Context, tx port.RepoTx) error {
		return tx.AcceptInvite(ctx, "inv-missing")
	})
}
