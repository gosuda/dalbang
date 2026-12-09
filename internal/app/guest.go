package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/app/approval"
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
var fileRoots = []string{port.HomeDir, port.WorkspaceDir}

// taskEnv is what the tools of one task share: the task's runner, whose
// status a tool moves while it waits for the computer or the screen, and
// what the agent last saw of the screen.
type taskEnv struct {
	r     *runner
	owner port.AccountID
	// model is the bot's model, which also gives Auto Review's verdicts.
	model port.ModelRef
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
	return env.run(ctx, port.ExecSpec{Argv: argv})
}

// run runs spec in /home/ubuntu with its output captured, and returns its
// exit status and its output with every vault value masked, cut at
// maxGuestOutput.
func (env *taskEnv) run(ctx context.Context, spec port.ExecSpec) (int, string, error) {
	_, r, err := env.computer(ctx)
	if err != nil {
		return 0, "", err
	}

	out := &cappedBuffer{}
	spec.WorkDir, spec.Stdout, spec.Stderr = "/home/ubuntu", out, out

	status, runErr := r.comp.Exec(ctx, spec)

	// The command's context may have ended; the scrub still runs.
	s, err := env.scrubber(context.WithoutCancel(ctx))
	if err != nil {
		return 0, "", err
	}

	return status, out.text(s), runErr
}

// cappedBuffer keeps the first maxGuestOutput bytes written to it, and
// scrubMargin more so a vault value that starts before the cap is whole when
// text masks it, and counts the rest. A command's stdout and stderr may
// write at once.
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

	keep := min(len(p), maxGuestOutput+scrubMargin-b.buf.Len())
	b.buf.Write(p[:keep])
	b.dropped += len(p) - keep

	return len(p), nil
}

// text returns the output with s's values masked, cut at maxGuestOutput.
func (b *cappedBuffer) text(s scrubber) string {
	b.mu.Lock()
	defer b.mu.Unlock()

	raw := b.buf.Bytes()
	out, shown := s.scrub(raw, maxGuestOutput)

	if cut := len(raw) - shown + b.dropped; cut > 0 {
		return fmt.Sprintf("%s\n[%d more bytes of output were cut]", out, cut)
	}

	return string(out)
}

type shellArgs struct {
	Command        string `json:"command"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
	// Variable names a command variable of the vault that the command gets
	// in its environment.
	Variable port.VaultItemName `json:"variable,omitempty"`
}

func (shellArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"command":{"type":"string","description":"A bash command line, run as the desktop user in /home/ubuntu."},"timeout_seconds":{"type":"integer","minimum":1,"maximum":600,"description":"Kill the command after this many seconds; 60 when left out."},"variable":{"type":"string","description":"The name of a command variable in the vault. The command gets its value in the environment variable the vault names, and you never see it; the owner allows such a command first."}},"required":["command"],"additionalProperties":false}`)
}

func (a shellArgs) Validate() error {
	switch {
	case strings.TrimSpace(a.Command) == "" || strings.ContainsRune(a.Command, 0):
		return &port.InvalidError{Field: "command", Reason: "must be a command line without NUL bytes"}
	case a.TimeoutSeconds < 0 || time.Duration(a.TimeoutSeconds)*time.Second > maxShellTimeout:
		return &port.InvalidError{Field: "timeout_seconds", Reason: "must be 1 to 600"}
	case a.Variable != "":
		return a.Variable.Validate()
	default:
		return nil
	}
}

var shellTool = typedTool[shellArgs]{
	Name:        "shell",
	Description: "Run a bash command on the computer and get its exit status and output.",
	Effect:      port.EffectWrite,
	// Its output can carry the text of files and pages.
	Untrusted: true,
	gated:     func(a shellArgs) bool { return approval.ShellAsksFirst(a.Command) },
	describe:  func(a shellArgs) (string, string) { return "Run a command", a.Command },
	runGranted: func(ctx context.Context, env *taskEnv, a shellArgs, g granted) (toolResult, error) {
		timeout := defaultShellTimeout
		if a.TimeoutSeconds > 0 {
			timeout = time.Duration(a.TimeoutSeconds) * time.Second
		}

		spec := port.ExecSpec{Argv: []string{"bash", "-lc", a.Command}}

		if a.Variable != "" {
			secret, err := env.commandVariable(ctx, a.Variable, g)
			if err != nil {
				return toolResult{}, err
			}

			spec = secretShell(a.Command, secret)
		}

		cmdCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		status, out, err := env.run(cmdCtx, spec)

		switch {
		case ctx.Err() == nil && errors.Is(cmdCtx.Err(), context.DeadlineExceeded):
			return toolResult{}, fmt.Errorf("the command ran past its %v timeout and was killed; its output so far:\n%s", timeout, out)
		case err != nil:
			return toolResult{}, err
		default:
			return textResult(fmt.Sprintf("exit status %d\n%s", status, out)), nil
		}
	},
	vaultItem: func(a shellArgs) port.VaultItemName { return a.Variable },
}

// systemPath is where a command that gets a command variable finds its
// programs: the image's root-owned folders only.
const systemPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// secretShell is the spec of command run with secret in its environment.
// The person allowed command alone, so nothing the desktop user can write
// runs with the secret first: bash reads no start-up file, as a login shell
// would ~/.bash_profile, ~/.bash_login or ~/.profile and a shell would the
// file BASH_ENV or ENV names, and programs come from systemPath, never from
// ~/.local/bin.
func secretShell(command string, secret port.SecretVar) port.ExecSpec {
	return port.ExecSpec{
		Argv:    []string{"/bin/bash", "--noprofile", "--norc", "-c", command},
		Env:     []string{"PATH=" + systemPath, "BASH_ENV=", "ENV="},
		Secrets: []port.SecretVar{secret},
	}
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
	targets:     port.TargetPath,
	target:      func(a readFilesArgs) string { return a.Path },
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
	describe:   func(a writeFileArgs) (string, string) { return "Write a file", a.Path },
	cardTarget: writeTarget,
	targets:    port.TargetPath,
	target:     func(a writeFileArgs) string { return a.Path },
}

// readScript prints the text of the file its argument names, and exits 3
// when there is no such file and 4 when the file holds more than
// maxGuestOutput bytes, which a read would cut.
var readScript = fmt.Sprintf(`[ -e "$1" ] || exit 3; [ "$(stat -c %%s -- "$1")" -le %d ] || exit 4; cat -- "$1"`, maxGuestOutput)

// writeTarget is the card's target of a write: the path, then the diff of
// the file's text now against a's content, or the whole content when the
// file is new or its text cannot be compared, with every vault value
// masked. The person allows exactly the bytes the card shows.
func writeTarget(ctx context.Context, env *taskEnv, a writeFileArgs) (string, error) {
	readCtx, cancel := context.WithTimeout(ctx, fileTimeout)
	defer cancel()

	status, current, err := env.exec(readCtx, "sh", "-c", readScript, "sh", a.Path)
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}

	var shown string

	switch {
	case err == nil && status == 0:
		shown = fileDiff(current, a.Content)
	case err == nil && status == 3:
		shown = "A new file:\n" + a.Content
	case err == nil && status == 4:
		shown = "Replaces a file too long to compare with:\n" + a.Content
	default:
		shown = "Replaces a file whose text could not be read with:\n" + a.Content
	}

	s, err := env.scrubber(ctx)
	if err != nil {
		return "", err
	}

	text, _ := s.scrub([]byte(a.Path+"\n"+shown), len(a.Path)+1+len(shown))

	return string(text), nil
}

// sharedEnds returns how many lines a and b share at the start, and then how
// many of the rest they share at the end.
func sharedEnds(a, b []string) (prefix, suffix int) {
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}

	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}

	return prefix, suffix
}

// diffContext is how many unchanged lines a diff shows around the change.
const diffContext = 2

// fileDiff returns how new differs from old as one unified diff hunk: the
// lines both share at the start and end stand outside it but for
// diffContext lines on each side, and every line between is shown removed
// from old and added from new. Lines are what newlines separate, so a
// text that ends in a newline ends in an empty line.
func fileDiff(old, new string) string {
	a, b := strings.Split(old, "\n"), strings.Split(new, "\n")

	prefix, suffix := sharedEnds(a, b)
	if prefix == len(a) && prefix == len(b) {
		return "The text does not change."
	}

	from := max(prefix-diffContext, 0)
	after := min(suffix, diffContext)
	oldEnd, newEnd := len(a)-suffix+after, len(b)-suffix+after

	var out strings.Builder

	fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", from+1, oldEnd-from, from+1, newEnd-from)

	for _, line := range a[from:prefix] {
		out.WriteString(" " + line + "\n")
	}

	for _, line := range a[prefix : len(a)-suffix] {
		out.WriteString("-" + line + "\n")
	}

	for _, line := range b[prefix : len(b)-suffix] {
		out.WriteString("+" + line + "\n")
	}

	for _, line := range a[len(a)-suffix : oldEnd] {
		out.WriteString(" " + line + "\n")
	}

	return out.String()
}
