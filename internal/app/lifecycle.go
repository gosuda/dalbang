package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"gosuda.org/dalbang/internal/port"
)

func (m *machine) wake(ctx context.Context, actor string) (port.ComputerStatus, error) {
	rec, err := m.settle(ctx)
	if err != nil {
		return port.ComputerStatus{}, err
	}

	switch rec.Status.State {
	case port.StateReady:
		m.used()

		return rec.Status, nil
	case port.StateAbsent:
		return m.provision(ctx, rec, actor)
	case port.StateDestroyed:
		// A destroy whose volumes did not all go finishes first, so the new
		// computer never boots on what the old one left.
		if err := m.c.host.DestroyVolumes(ctx, m.owner); err != nil {
			return port.ComputerStatus{}, fmt.Errorf("delete the destroyed computer's files: %w", err)
		}

		return m.provision(ctx, rec, actor)
	case port.StateHibernated:
		booting, err := m.move(ctx, rec, transition{to: to(port.StateBooting), checkpoint: rec.Checkpoint, heldSites: rec.HeldSites, heldTabs: rec.HeldTabs, cause: port.CauseRequested, actor: actor})
		if err != nil {
			return port.ComputerStatus{}, err
		}

		return m.boot(ctx, booting, actor, resumption{ref: rec.Checkpoint, heldSites: rec.HeldSites, heldTabs: rec.HeldTabs, fallback: port.DetailColdBootFallback})
	case port.StateFailed:
		return port.ComputerStatus{}, fmt.Errorf("the computer failed; recover it instead: %w", port.ErrConflict)
	default:
		return port.ComputerStatus{}, fmt.Errorf("a %s computer cannot wake: %w", rec.Status.State, port.ErrConflict)
	}
}

// provision makes rec's volumes ready and boots the computer cold. The
// host's first Boot creates the volumes, so the work happens while Booting.
func (m *machine) provision(ctx context.Context, rec port.ComputerRecord, actor string) (port.ComputerStatus, error) {
	provisioning, err := m.move(ctx, rec, transition{to: to(port.StateProvisioning), cause: port.CauseRequested, actor: actor})
	if err != nil {
		return port.ComputerStatus{}, err
	}

	booting, err := m.move(ctx, provisioning, transition{to: to(port.StateBooting), cause: port.CauseFinished, actor: actor})
	if err != nil {
		return port.ComputerStatus{}, err
	}

	return m.boot(ctx, booting, actor, resumption{})
}

// resumption is where a boot starts from: the checkpoint ref, whose tabs of
// heldTabs stay held, or every tab when it names heldSites and no tab, when
// it restores, and otherwise the volumes, with fallback as the detail of the
// Ready status. The zero resumption boots cold.
type resumption struct {
	ref       port.CheckpointRef
	heldSites []string
	heldTabs  []port.TabID
	fallback  port.StatusDetail
}

// boot starts the Booting computer of rec with a new screen password, under
// its owner's policy now, from where resume says. The computer ends Ready, which drops the checkpoint
// the record names since a restore uses it up, or Failed, which keeps it
// for the recovery to delete.
func (m *machine) boot(ctx context.Context, rec port.ComputerRecord, actor string, resume resumption) (port.ComputerStatus, error) {
	spec := port.ComputerSpec{Owner: m.owner, ScreenPassword: newScreenPassword()}

	sealer, err := m.c.keys.checkpoints(ctx, m.c.repo, m.owner)
	if errors.Is(err, errKeyLocked) {
		slog.ErrorContext(ctx, "the computer runs without checkpoints: its restore and hibernation fail, and it boots cold", "owner", m.owner, "err", err)

		sealer, err = lockedSealer{err}, nil
	}

	spec.Checkpoints = sealer

	if err == nil {
		spec.Policy, err = m.c.policy(ctx, m.owner)
	}

	var (
		comp   port.Computer
		detail port.StatusDetail
	)
	if err == nil {
		comp, detail, err = m.start(ctx, spec, resume)
	}

	if err != nil {
		slog.ErrorContext(ctx, "the computer did not start", "owner", m.owner, "err", err)

		failed, err := m.fail(ctx, rec, port.FailedBooting)

		return failed.Status, err
	}

	ready, err := m.move(ctx, rec, transition{to: port.ComputerStatus{State: port.StateReady, Detail: detail}, cause: port.CauseFinished, actor: actor})
	if err != nil {
		stopQuietly(ctx, m.owner, comp)

		return port.ComputerStatus{}, err
	}

	m.enterReady(ctx, comp, spec.ScreenPassword, spec.Policy)

	return ready.Status, nil
}

func (m *machine) start(ctx context.Context, spec port.ComputerSpec, resume resumption) (port.Computer, port.StatusDetail, error) {
	if resume.ref != "" {
		comp, err := m.c.host.Restore(ctx, spec, resume.ref)
		if err == nil {
			m.holds.restore(resume.heldTabs, resume.heldSites)

			return comp, "", nil
		}

		slog.WarnContext(ctx, "the checkpoint did not restore; booting the computer cold from its volumes", "owner", m.owner, "err", err)
	}

	comp, err := m.c.host.Boot(ctx, spec)
	if err == nil {
		m.holds.restore(nil, nil)
	}

	return comp, resume.fallback, err
}

// hibernate saves rec's Ready computer and stops it. Its lease and screen
// connection end first, so the save keeps no key held. A save that fails
// still stops the computer, and its next wake boots cold.
func (m *machine) hibernate(ctx context.Context, rec port.ComputerRecord, cause port.StateChangeCause, actor string) (port.ComputerStatus, error) {
	if rec.Status.State == port.StateHibernated {
		return rec.Status, nil
	}

	if err := port.CheckTransition(rec.Status.State, to(port.StateHibernated)); err != nil {
		return port.ComputerStatus{}, err
	}

	when := leaveNow
	if cause == port.CauseIdle {
		when = leaveIfIdle
	}

	comp, holder := m.leaveReady(ctx, when)
	if comp == nil {
		// In use after all: the idle-out yields to the use.
		return rec.Status, nil
	}

	tr := transition{to: to(port.StateHibernated), cause: cause, actor: actor, also: m.humanChanged(holder)}

	ref, err := comp.Checkpoint(ctx)
	if err != nil {
		slog.WarnContext(ctx, "the computer could not be saved; it stops, and its next wake boots cold", "owner", m.owner, "err", err)
	} else {
		tr.checkpoint = ref
		tr.heldTabs, tr.heldSites = m.holds.checkpoint()
	}

	stopQuietly(ctx, m.owner, comp)

	hibernated, err := m.move(ctx, rec, tr)
	if err != nil {
		// The computer has stopped, so the record must not stay Ready: the
		// next settle stores the hibernation, checkpoint and all.
		// shortcut: only this process remembers it; a server that stops
		// first leaves the checkpoint unnamed, and the log names it for
		// the operator.
		slog.ErrorContext(ctx, "the hibernation could not be stored; the next change of the computer stores it", "owner", m.owner, "checkpoint", ref, "err", err)
		m.unrecorded = &tr

		return port.ComputerStatus{}, err
	}

	return hibernated.Status, nil
}

// reset stops a Ready computer or drops a Hibernated one's checkpoint, then
// boots it cold from its volumes. It stores Resetting before it ends
// anything, so a reset whose write fails leaves the computer as it was.
func (m *machine) reset(ctx context.Context, actor string) (port.ComputerStatus, error) {
	rec, err := m.settle(ctx)
	if err != nil {
		return port.ComputerStatus{}, err
	}

	if err := port.CheckTransition(rec.Status.State, to(port.StateResetting)); err != nil {
		return port.ComputerStatus{}, err
	}

	resetting, err := m.move(ctx, rec, transition{to: to(port.StateResetting), checkpoint: rec.Checkpoint, heldSites: rec.HeldSites, heldTabs: rec.HeldTabs, cause: port.CauseRequested, actor: actor})
	if err != nil {
		return port.ComputerStatus{}, err
	}

	comp, holder := m.leaveReady(ctx, leaveNow)
	humanChanged := m.humanChanged(holder)

	var drop []error
	if comp != nil {
		drop = append(drop, comp.Stop(ctx))
	}
	if rec.Checkpoint != "" {
		drop = append(drop, m.c.host.DiscardCheckpoint(ctx, rec.Checkpoint))
	}

	if err := errors.Join(drop...); err != nil {
		slog.ErrorContext(ctx, "the computer could not be reset", "owner", m.owner, "err", err)

		failed, err := m.fail(ctx, resetting, port.FailedResetting, humanChanged...)

		return failed.Status, err
	}

	booting, err := m.move(ctx, resetting, transition{to: to(port.StateBooting), cause: port.CauseFinished, actor: actor, also: humanChanged})
	if err != nil {
		return port.ComputerStatus{}, err
	}

	return m.boot(ctx, booting, actor, resumption{})
}

// recover redoes the step a Failed computer failed in: provisioning, or a
// cold boot from its volumes. It drops any checkpoint first, so a recovered
// computer never resumes a state from before its failure.
func (m *machine) recover(ctx context.Context, actor string) (port.ComputerStatus, error) {
	rec, err := m.settle(ctx)
	if err != nil {
		return port.ComputerStatus{}, err
	}

	if rec.Status.State != port.StateFailed {
		return port.ComputerStatus{}, fmt.Errorf("only a failed computer recovers, not a %s one: %w", rec.Status.State, port.ErrConflict)
	}

	m.discardQuietly(ctx, rec.Checkpoint)

	if f := rec.Status.Failure; f != nil && f.Cause == port.FailedProvisioning {
		return m.provision(ctx, rec, actor)
	}

	booting, err := m.move(ctx, rec, transition{to: to(port.StateBooting), cause: port.CauseRequested, actor: actor})
	if err != nil {
		return port.ComputerStatus{}, err
	}

	return m.boot(ctx, booting, actor, resumption{})
}

func stopQuietly(ctx context.Context, owner port.AccountID, comp port.Computer) {
	if comp == nil {
		return
	}

	if err := comp.Stop(ctx); err != nil {
		slog.ErrorContext(ctx, "the computer did not stop cleanly", "owner", owner, "err", err)
	}
}

// discardQuietly deletes ref, if any. A checkpoint it cannot delete stays on
// the host, unnamed by any record and so never restored, and the server log
// names it for the operator to delete.
func (m *machine) discardQuietly(ctx context.Context, ref port.CheckpointRef) {
	if ref == "" {
		return
	}

	if err := m.c.host.DiscardCheckpoint(ctx, ref); err != nil {
		slog.ErrorContext(ctx, "a checkpoint no record names could not be deleted", "owner", m.owner, "checkpoint", ref, "err", err)
	}
}
