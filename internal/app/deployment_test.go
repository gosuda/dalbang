package app_test

import (
	"context"
	"errors"
	"testing"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/disk"
	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/port"
)

// TestSetupClaimed_followsTheClaim: an instance is unclaimed before its
// first setup token and while the token waits, and claimed once Setup ran.
func TestSetupClaimed_followsTheClaim(t *testing.T) {
	a, _ := newApp(t)

	wantClaimed(t, a, "before the first token", false)
	issue(t, a)
	wantClaimed(t, a, "with a token issued", false)
	setUp(t, a)
	wantClaimed(t, a, "after Setup", true)
}

// TestSetupClaimed_storageFails: a storage failure is an error, never an
// answer, since "unclaimed" would offer the first-run screen on a claimed
// instance.
func TestSetupClaimed_storageFails(t *testing.T) {
	broken := errors.New("disk I/O error")
	a := appWith(t, setupTokenFails{Repo: memrepo.New(), err: broken}, app.Computers{}, app.Agent{})

	if claimed, err := a.SetupClaimed(t.Context()); !errors.Is(err, broken) {
		t.Errorf("SetupClaimed = %t, %v; want the storage failure", claimed, err)
	}
}

func wantClaimed(t *testing.T, a *app.App, when string, want bool) {
	t.Helper()

	got, err := a.SetupClaimed(t.Context())
	if err != nil || got != want {
		t.Errorf("SetupClaimed %s = %t, %v; want %t", when, got, err, want)
	}
}

// setupTokenFails is a repo whose SetupToken fails with err.
type setupTokenFails struct {
	port.Repo
	err error
}

func (r setupTokenFails) Tx(ctx context.Context, fn func(context.Context, port.RepoTx) error) error {
	return r.Repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		return fn(ctx, failingSetupToken{RepoTx: tx, err: r.err})
	})
}

type failingSetupToken struct {
	port.RepoTx
	err error
}

func (t failingSetupToken) SetupToken(context.Context) (port.TokenHash, error) {
	return port.TokenHash{}, t.err
}

// TestServerStatus_measuresTheDisk: each status measures the disk afresh, so
// space freed by the operator clears the warning; a failed measurement is an
// error rather than a disk reported fine; and voice and realtime are
// unavailable on a server started without a speech endpoint.
func TestServerStatus_measuresTheDisk(t *testing.T) {
	const gib = 1 << 30

	meter := &disk.Meter{Reading: port.DiskSpace{Free: 5 * gib, Total: 1000 * gib}}
	a, err := app.New(memrepo.New(), app.Computers{}, app.Agent{}, meter)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	_, sess := setUp(t, a)
	p := authenticate(t, a, sess.AccessToken)

	wantStatus := func(when string, want port.ServerStatus) {
		t.Helper()

		got, err := a.ServerStatus(t.Context(), p)
		if err != nil || got != want {
			t.Errorf("ServerStatus %s = %+v, %v; want %+v", when, got, err, want)
		}
	}

	wantStatus("with 5 GiB free", port.ServerStatus{Voice: port.Unavailable, Realtime: port.Unavailable, Disk: port.DiskNearlyFull, Push: port.Unavailable, Email: port.EmailUnavailable})

	meter.Reading.Free = 500 * gib
	wantStatus("once 500 GiB are free", port.ServerStatus{Voice: port.Unavailable, Realtime: port.Unavailable, Disk: port.DiskOK, Push: port.Unavailable, Email: port.EmailUnavailable})

	meter.Err = errors.New("statfs data: input/output error")
	if got, err := a.ServerStatus(t.Context(), p); !errors.Is(err, meter.Err) {
		t.Errorf("ServerStatus with a failing meter = %+v, %v; want its error", got, err)
	}
}

// TestServerStatus_reportsVoice: voice is available on a server started
// with a speech endpoint, and realtime conversations once it has a realtime
// model too; a realtime model without a speech endpoint is refused, since
// dictation and voice memos would then fail on a server that says it takes
// voice.
func TestServerStatus_reportsVoice(t *testing.T) {
	cases := []struct {
		name string
		ag   app.Agent
		want port.ServerStatus
	}{
		{"speech", app.Agent{Speech: speechEndpoint{}}, port.ServerStatus{Voice: port.Available, Realtime: port.Unavailable, Push: port.Unavailable, Email: port.EmailUnavailable}},
		{"speech and realtime", app.Agent{Speech: speechEndpoint{}, Realtime: realtimeModel{}}, port.ServerStatus{Voice: port.Available, Realtime: port.Available, Push: port.Unavailable, Email: port.EmailUnavailable}},
	}

	for _, tc := range cases {
		a, err := app.New(memrepo.New(), app.Computers{}, tc.ag, &disk.Meter{Reading: port.DiskSpace{Free: 1 << 40, Total: 1 << 40}})
		if err != nil {
			t.Fatalf("New with %s: %v", tc.name, err)
		}

		_, sess := setUp(t, a)
		tc.want.Disk = port.DiskOK

		if got, err := a.ServerStatus(t.Context(), authenticate(t, a, sess.AccessToken)); err != nil || got != tc.want {
			t.Errorf("ServerStatus with %s = %+v, %v; want %+v", tc.name, got, err, tc.want)
		}
	}

	if _, err := app.New(memrepo.New(), app.Computers{}, app.Agent{Realtime: realtimeModel{}}, &disk.Meter{}); err == nil {
		t.Error("New accepted a realtime model without a speech endpoint")
	}
}

// speechEndpoint and realtimeModel stand for a configured speech endpoint
// and realtime model; ServerStatus only asks whether there is one.
type (
	speechEndpoint struct{ port.Speech }
	realtimeModel  struct{ port.Realtime }
)

// TestNew_needsADisk: an App without a disk to measure would answer every
// server status with a fault, so New refuses it.
func TestNew_needsADisk(t *testing.T) {
	if _, err := app.New(memrepo.New(), app.Computers{}, app.Agent{}, nil); err == nil {
		t.Error("New accepted no disk")
	}
}
