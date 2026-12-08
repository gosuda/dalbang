package computer_test

import (
	"errors"
	"image"
	"io"
	"testing"

	"gosuda.org/dalbang/internal/fake/computer"
	"gosuda.org/dalbang/internal/out/rfb"
	"gosuda.org/dalbang/internal/port"
)

var spec = port.ComputerSpec{Owner: "acc-ada", ScreenPassword: "pa$w0rd", Checkpoints: plainSealer{}}

// plainSealer seals by prefixing an age header, which is enough for the
// host to store and restore with.
type plainSealer struct{}

func (plainSealer) Seal(dst io.Writer) (io.WriteCloser, error) {
	_, err := io.WriteString(dst, sealedPrefix)

	return nopCloser{dst}, err
}

func (plainSealer) Open(src io.Reader) (io.Reader, error) {
	head := make([]byte, len(sealedPrefix))
	if _, err := io.ReadFull(src, head); err != nil || string(head) != sealedPrefix {
		return nil, errors.New("not sealed")
	}

	return src, nil
}

const sealedPrefix = "sealed\n"

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

func boot(t *testing.T, h *computer.Host, s port.ComputerSpec) port.Computer {
	t.Helper()

	c, err := h.Boot(t.Context(), s)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}

	return c
}

// TestComputer_checkpointNeedsClosedConnections: the save fails while a
// guest connection is open, as gvx's does, so an app that checkpoints
// before closing its screen fails the app's tests too.
func TestComputer_checkpointNeedsClosedConnections(t *testing.T) {
	h := computer.NewHost(image.NewRGBA(image.Rect(0, 0, 8, 8)), nil)
	c := boot(t, h, spec)

	conn, err := c.DialGuest(t.Context(), port.GuestScreenPort)
	if err != nil {
		t.Fatalf("DialGuest: %v", err)
	}
	if _, err := c.Checkpoint(t.Context()); err == nil {
		t.Error("Checkpoint with a guest connection open succeeded")
	}

	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Checkpoint(t.Context()); err != nil {
		t.Errorf("Checkpoint once the connection closed: %v", err)
	}
}

// TestHost_restoreUsesUpCheckpoint: a checkpoint restores once, and a
// failed restore uses it up too, so an app that restores a ref twice or
// keeps one after a failure finds it gone.
func TestHost_restoreUsesUpCheckpoint(t *testing.T) {
	h := computer.NewHost(image.NewRGBA(image.Rect(0, 0, 8, 8)), nil)

	ref, err := boot(t, h, spec).Checkpoint(t.Context())
	if err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}

	h.FailNext(computer.OpRestore, errors.New("corrupt"))
	if _, err := h.Restore(t.Context(), spec, ref); err == nil {
		t.Fatal("Restore told to fail succeeded")
	}
	if _, err := h.Restore(t.Context(), spec, ref); err == nil {
		t.Error("a second Restore of a used checkpoint succeeded")
	}
	if got := h.Checkpoints(); len(got) != 0 {
		t.Errorf("checkpoints after the restore = %v, want none", got)
	}
}

// TestHost_refusesSecondComputer: an owner has one computer at a time, and
// each refused start is counted for the app's tests to assert none.
func TestHost_refusesSecondComputer(t *testing.T) {
	h := computer.NewHost(image.NewRGBA(image.Rect(0, 0, 8, 8)), nil)
	boot(t, h, spec)

	if _, err := h.Boot(t.Context(), spec); err == nil {
		t.Error("a second Boot beside a running computer succeeded")
	}
	if got := h.Refused(); got != 1 {
		t.Errorf("Refused = %d, want 1", got)
	}
}

// TestComputer_screenNeedsItsPassword: the guest's RFB server takes the
// screen password the computer started with and no other, so an app test
// that reaches the screen proves the app kept the right password.
func TestComputer_screenNeedsItsPassword(t *testing.T) {
	h := computer.NewHost(image.NewRGBA(image.Rect(0, 0, 8, 8)), nil)
	c := boot(t, h, spec)

	for _, tc := range []struct {
		password string
		ok       bool
	}{{"wrong!", false}, {spec.ScreenPassword, true}} {
		conn, err := c.DialGuest(t.Context(), port.GuestScreenPort)
		if err != nil {
			t.Fatalf("DialGuest: %v", err)
		}

		client, err := rfb.Connect(t.Context(), conn, rfb.Config{Password: tc.password})
		if err == nil {
			err = client.Close()
		}
		if (err == nil) != tc.ok || (!tc.ok && !errors.Is(err, rfb.ErrAuth)) {
			t.Errorf("connect with password %q: error %v, want success %t", tc.password, err, tc.ok)
		}
	}
}
