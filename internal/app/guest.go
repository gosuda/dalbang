package app

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

const (
	defaultShellTimeout = time.Minute
	maxShellTimeout     = 10 * time.Minute
	// fileTimeout bounds a file tool's command, which a FIFO or a hung
	// mount could otherwise hold for good.
	fileTimeout = 30 * time.Second
	// maxGuestOutput caps what a command or a file read returns to the
	// model: a long log's worth, which keeps one result from filling the
	// context.
	maxGuestOutput = 64 << 10
	// maxWriteBytes caps a file write, which travels as one argument of a
	// guest command; Linux caps one argument at 128 KiB.
	maxWriteBytes = 64 << 10
)

// The folders the file tools reach: the volumes that outlive a reset.
var fileRoots = []string{"/home/ubuntu", "/workspace"}

// mediaDir is the folder of the desktop user's home that generated media is
// saved in, where a browser puts what it downloads.
const mediaDir = "Downloads"

// taskEnv is what the tools of one task share: the task's runner, whose
// status a tool moves while it waits for the computer or the screen, and
// what the agent last saw of the screen.
type taskEnv struct {
	r     *runner
	owner port.AccountID
	caps  port.ModelCapabilities
	view  view
	// screenAnswers is whether every result of a computer call must hold a
	// screenshot, as the model's built-in tool takes nothing else.
	screenAnswers bool
}

// computer returns the account's Ready computer. One that is not Ready
// blocks the task on the computer while it wakes; one that cannot wake fails
// the task.
func (env *taskEnv) computer(ctx context.Context) (*machine, *running, error) {
	m := env.r.a.computers.machine(env.owner)

	for {
		m.mu.Lock()
		r := m.run
		m.mu.Unlock()

		if r != nil {
			m.used()

			return m, r, nil
		}

		if err := env.wake(ctx); err != nil {
			return nil, nil, err
		}
	}
}

// wake wakes the account's computer from Blocked on the computer, and moves
// the task back to Working once it is Ready.
func (env *taskEnv) wake(ctx context.Context) error {
	blocked := port.TaskStatus{State: port.TaskBlocked, Problem: port.ProblemComputer}
	if err := env.r.move(ctx, blocked, botStream(env.r.bot)); err != nil {
		return err
	}

	status, err := env.r.a.computers.change(ctx, env.owner, func(ctx context.Context, m *machine) (port.ComputerStatus, error) {
		return m.wake(ctx, botStream(env.r.bot))
	})

	switch {
	case ctx.Err() != nil:
		return context.Cause(ctx)
	case errors.Is(err, errShuttingDown):
		return err
	case err != nil || status.State != port.StateReady:
		return errors.Join(err, failed(port.ProblemComputer))
	}

	return env.r.move(ctx, port.TaskStatus{State: port.TaskWorking}, botStream(env.r.bot))
}

// exec runs argv in the guest as the desktop user and returns its exit
// status and its output, cut at maxGuestOutput.
func (env *taskEnv) exec(ctx context.Context, argv ...string) (int, string, error) {
	_, r, err := env.computer(ctx)
	if err != nil {
		return 0, "", err
	}

	out := &cappedBuffer{}

	status, err := r.comp.Exec(ctx, port.ExecSpec{Argv: argv, WorkDir: "/home/ubuntu", Stdout: out, Stderr: out})
	if err != nil {
		return 0, out.String(), err
	}

	return status, out.String(), nil
}

// cappedBuffer keeps the first maxGuestOutput bytes written to it and
// counts the rest. A command's stdout and stderr may write at once.
type cappedBuffer struct {
	mu sync.Mutex
	// +checklocks:mu
	buf bytes.Buffer
	// +checklocks:mu
	dropped int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	keep := min(len(p), maxGuestOutput-b.buf.Len())
	b.buf.Write(p[:keep])
	b.dropped += len(p) - keep

	return len(p), nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.dropped > 0 {
		return fmt.Sprintf("%s\n[%d more bytes of output were cut]", b.buf.String(), b.dropped)
	}

	return b.buf.String()
}

// save writes made, of kind, into mediaDir on the computer, owned by the
// desktop user, and returns its path there. The file is named after its
// bytes, so saving the same media again rewrites the file as it was.
func (env *taskEnv) save(ctx context.Context, kind port.MediaKind, made port.GeneratedMedia) (string, error) {
	data, err := env.r.a.repo.Blob(ctx, made.Blob)
	if err != nil {
		return "", fmt.Errorf("read the %s: %w", kind, err)
	}

	_, r, err := env.computer(ctx)
	if err != nil {
		return "", err
	}

	home := fileRoots[0]
	name := fmt.Sprintf("%s/%s-%.12s.%s", mediaDir, kind, strings.TrimPrefix(string(made.Blob), "sha256-"), path.Base(made.MediaType))

	archive, packed := io.Pipe()

	var packing sync.WaitGroup

	packing.Go(func() { packed.CloseWithError(packFile(packed, name, data)) })

	err = r.comp.Import(ctx, port.ImportSpec{Dir: home}, archive)
	archive.CloseWithError(err)
	packing.Wait()

	if err != nil {
		return "", fmt.Errorf("save the %s on the computer: %w", kind, err)
	}

	return path.Join(home, name), nil
}

// packFile writes to w a tar archive of the file name holding data, and of
// its folder, so the import makes the folder the desktop user's too.
func packFile(w io.Writer, name string, data []byte) error {
	tw := tar.NewWriter(w)

	err := errors.Join(
		tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: path.Dir(name) + "/"}),
		tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(data))}),
	)
	if err != nil {
		return err
	}

	if _, err := tw.Write(data); err != nil {
		return err
	}

	return tw.Close()
}

type shellArgs struct {
	Command        string `json:"command"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
}

func (shellArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"command":{"type":"string","description":"A bash command line, run as the desktop user in /home/ubuntu."},"timeout_seconds":{"type":"integer","minimum":1,"maximum":600,"description":"Kill the command after this many seconds; 60 when left out."}},"required":["command"],"additionalProperties":false}`)
}

func (a shellArgs) Validate() error {
	switch {
	case strings.TrimSpace(a.Command) == "" || strings.ContainsRune(a.Command, 0):
		return &port.InvalidError{Field: "command", Reason: "must be a command line without NUL bytes"}
	case a.TimeoutSeconds < 0 || time.Duration(a.TimeoutSeconds)*time.Second > maxShellTimeout:
		return &port.InvalidError{Field: "timeout_seconds", Reason: "must be 1 to 600"}
	default:
		return nil
	}
}

var shellTool = typedTool[shellArgs]{
	Name:        "shell",
	Description: "Run a bash command on the computer and get its exit status and output.",
	// A command can open a connection, and carry out what it reads.
	Effect:   port.EffectExternal,
	describe: func(a shellArgs) (string, string) { return "Run a command", a.Command },
	// Its output can carry the text of files and pages.
	Untrusted: true,
	run: func(ctx context.Context, env *taskEnv, a shellArgs) (toolResult, error) {
		timeout := defaultShellTimeout
		if a.TimeoutSeconds > 0 {
			timeout = time.Duration(a.TimeoutSeconds) * time.Second
		}

		cmdCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		status, out, err := env.exec(cmdCtx, "bash", "-lc", a.Command)

		switch {
		case ctx.Err() == nil && errors.Is(cmdCtx.Err(), context.DeadlineExceeded):
			return toolResult{}, fmt.Errorf("the command ran past its %v timeout and was killed; its output so far:\n%s", timeout, out)
		case err != nil:
			return toolResult{}, err
		default:
			return textResult(fmt.Sprintf("exit status %d\n%s", status, out)), nil
		}
	},
}

// checkFilePath accepts an absolute path inside one of fileRoots, after
// cleaning.
// shortcut: a symlink under a root can lead out of it; the tools run as the
// desktop user, which reaches nothing it could not reach from the shell.
func checkFilePath(p string) error {
	clean := path.Clean(p)
	for _, root := range fileRoots {
		if path.IsAbs(p) && (clean == root || strings.HasPrefix(clean, root+"/")) && !strings.ContainsRune(p, 0) {
			return nil
		}
	}

	return &port.InvalidError{Field: "path", Reason: "must be an absolute path under /home/ubuntu or /workspace"}
}

type fileAction string

const (
	fileRead fileAction = "read"
	fileList fileAction = "list"
)

type readFilesArgs struct {
	Action fileAction `json:"action"`
	Path   string     `json:"path"`
}

func (readFilesArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"action":{"type":"string","enum":["read","list"],"description":"read a file's text, or list a folder."},"path":{"type":"string","description":"An absolute path under /home/ubuntu or /workspace."}},"required":["action","path"],"additionalProperties":false}`)
}

func (a readFilesArgs) Validate() error {
	if a.Action != fileRead && a.Action != fileList {
		return &port.InvalidError{Field: "action", Reason: "must be read or list"}
	}

	return checkFilePath(a.Path)
}

var readFilesTool = typedTool[readFilesArgs]{
	Name:        "files",
	Description: "Read a text file or list a folder on the computer, under /home/ubuntu or /workspace.",
	Effect:      port.EffectRead,
	Untrusted:   true,
	run: func(ctx context.Context, env *taskEnv, a readFilesArgs) (toolResult, error) {
		argv := []string{"ls", "-la", "--", a.Path}
		if a.Action == fileRead {
			argv = []string{"cat", "--", a.Path}
		}

		ctx, cancel := context.WithTimeout(ctx, fileTimeout)
		defer cancel()

		status, out, err := env.exec(ctx, argv...)

		switch {
		case err != nil:
			return toolResult{}, err
		case status != 0:
			return toolResult{}, fmt.Errorf("%s %s failed with exit status %d: %s", a.Action, a.Path, status, out)
		default:
			return textResult(out), nil
		}
	},
}

type writeFileArgs struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

func (writeFileArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"An absolute path under /home/ubuntu or /workspace; missing folders are made."},"content":{"type":"string","description":"The whole new text of the file, at most 64 KiB."}},"required":["path","content"],"additionalProperties":false}`)
}

func (a writeFileArgs) Validate() error {
	if len(a.Content) > maxWriteBytes || strings.ContainsRune(a.Content, 0) {
		return &port.InvalidError{Field: "content", Reason: "must be at most 64 KiB without NUL bytes"}
	}

	return checkFilePath(a.Path)
}

// writeScript writes its second argument to the file its first names,
// making the folders on the way.
const writeScript = `mkdir -p -- "$(dirname -- "$1")" && printf '%s' "$2" > "$1"`

var writeFileTool = typedTool[writeFileArgs]{
	Name:        "write_file",
	Description: "Write a text file on the computer, under /home/ubuntu or /workspace, replacing what it held.",
	Effect:      port.EffectWrite,
	run: func(ctx context.Context, env *taskEnv, a writeFileArgs) (toolResult, error) {
		ctx, cancel := context.WithTimeout(ctx, fileTimeout)
		defer cancel()

		status, out, err := env.exec(ctx, "sh", "-c", writeScript, "sh", a.Path, a.Content)

		switch {
		case err != nil:
			return toolResult{}, err
		case status != 0:
			return toolResult{}, fmt.Errorf("writing %s failed with exit status %d: %s", a.Path, status, out)
		default:
			return textResult(fmt.Sprintf("wrote %d bytes to %s", len(a.Content), a.Path)), nil
		}
	},
	describe: func(a writeFileArgs) (string, string) { return "Write a file", a.Path },
}
