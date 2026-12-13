//go:build linux || darwin

package gvx

import (
	"errors"
	"log/slog"
	"os/exec"
	"sync"
	"testing"
	"time"
)

// TestWorkerCmd_waitEndsWhileADescendantHoldsTheOutput: the wait for a
// worker that exited ends soon even when a process it left holds its
// output open, so the owner's slot frees.
func TestWorkerCmd_waitEndsWhileADescendantHoldsTheOutput(t *testing.T) {
	cmd := workerCmd(t.Context(), nil, &outputLog{log: slog.New(slog.DiscardHandler)}, "/bin/sh")
	cmd.Path, cmd.Args = "/bin/sh", []string{"sh", "-c", "sleep 30 & exit 3"}

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	waited := make(chan error, 1)

	var waiting sync.WaitGroup
	defer waiting.Wait()

	waiting.Go(func() { waited <- cmd.Wait() })

	select {
	case err := <-waited:
		if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 3 {
			t.Errorf("Wait() = %v, want exit status 3", err)
		}
	case <-time.After(killWait):
		t.Fatalf("Wait() still runs %v after the worker exited", killWait)
	}
}
