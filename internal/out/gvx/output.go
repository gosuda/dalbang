//go:build linux

package gvx

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
)

// maxOutputLine bounds a log record of worker output. The guest writes what
// it likes, so a line without an end must not grow without limit.
const maxOutputLine = 4 << 10

// workerEnvNames are the variables the worker reads: what Go and gvx need to
// find the home and temporary directories, and gvx's debugging switches. The
// server's environment holds provider keys and other secrets, which a worker
// that runs guest code must not hold, so nothing else passes.
var workerEnvNames = []string{
	"PATH",
	"HOME",
	"TMPDIR",
	"GVX_ALLOW_NO_HYPERVISOR",
	"GVX_DEBUG_LOG",
	"GVX_STRACE",
	"GVX_SYSTRAP_SUBBLOCKS",
}

// workerEnv keeps the entries of environ that workerEnvNames names. It never
// returns nil, which exec.Cmd would read as the whole server environment.
func workerEnv(environ []string) []string {
	env := []string{}

	for _, kv := range environ {
		name, _, ok := strings.Cut(kv, "=")
		if ok && slices.Contains(workerEnvNames, name) {
			env = append(env, kv)
		}
	}

	return env
}

// outputLog logs the output of a worker and its guest's init line by line at
// debug level. exec.Cmd calls Write from one goroutine and returns from Wait
// only after the last Write, so flush after Wait needs no lock.
type outputLog struct {
	log  *slog.Logger
	part []byte
}

func (o *outputLog) Write(p []byte) (int, error) {
	o.part = append(o.part, p...)

	for {
		line, rest, ok := bytes.Cut(o.part, []byte("\n"))
		if !ok && len(o.part) < maxOutputLine {
			return len(p), nil
		}

		if !ok || len(line) > maxOutputLine {
			line, rest = o.part[:maxOutputLine], o.part[maxOutputLine:]
		}

		// exec.Cmd's copy goroutine has no context to give.
		o.emit(context.Background(), line)
		o.part = append(o.part[:0], rest...)
	}
}

// flush logs the last line when the output ended without a newline.
func (o *outputLog) flush(ctx context.Context) {
	if len(o.part) > 0 {
		o.emit(ctx, o.part)
		o.part = nil
	}
}

func (o *outputLog) emit(ctx context.Context, line []byte) {
	o.log.DebugContext(ctx, "computer output", "line", string(line))
}
