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

// run runs spec in /home/ubuntu with its output captured, and returns its
// exit status and its output with every vault value masked, cut at
// maxGuestOutput.
func (env *taskEnv) run(ctx context.Context, spec port.ExecSpec) (int, string, error) {
	status, out, runErr := env.exec(ctx, spec)
	if out == nil {
		return 0, "", runErr
	}

	// The command's context may have ended; the scrub still runs.
	s, err := env.scrubber(context.WithoutCancel(ctx))
	if err != nil {
		return 0, "", err
	}

	return status, out.text(s), runErr
}

// exec runs spec in /home/ubuntu and returns its exit status and its output
// as it came, which only the server reads: run masks what reaches the model.
// The output is nil when the computer could not be had.
func (env *taskEnv) exec(ctx context.Context, spec port.ExecSpec) (int, *cappedBuffer, error) {
	_, r, err := env.computer(ctx)
	if err != nil {
		return 0, nil, err
	}

	out := &cappedBuffer{}
	spec.WorkDir, spec.Stdout, spec.Stderr = "/home/ubuntu", out, out

	status, err := r.comp.Exec(ctx, spec)

	return status, out, err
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

// raw returns the output as it came, all that b kept of it.
func (b *cappedBuffer) raw() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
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
// cleaning. The file tools check it again once the guest resolved the path,
// so a symbolic link under a root cannot lead them out of it.
func checkFilePath(p string) error {
	clean := path.Clean(p)
	for _, root := range fileRoots {
		if path.IsAbs(p) && (clean == root || strings.HasPrefix(clean, root+"/")) && !strings.ContainsRune(p, 0) {
			return nil
		}
	}

	return &port.InvalidError{Field: "path", Reason: "must be an absolute path under /home/ubuntu or /workspace"}
}

// fileShell is the spec of a file tool's script, run with args by the
// system's sh. Its programs, realpath among them, come from systemPath only,
// never from a folder the desktop user can write, so nothing a call could
// plant answers for where a path leads.
func fileShell(script string, args ...string) port.ExecSpec {
	return port.ExecSpec{
		Argv: append([]string{"/bin/sh", "-c", script, "sh"}, args...),
		Env:  []string{"PATH=" + systemPath, "BASH_ENV=", "ENV="},
	}
}

// resolveScript prints the path its first argument names with every
// symbolic link on the way resolved, missing components kept as named.
// With "keep-last" as its second argument it resolves all but the last
// component, as a write that replaces the file a path names needs, and
// exits 3 when that component is a link, which a write never follows. The
// link test reads the path as dirname and basename, as the printed path
// does, since a trailing slash would have it follow the link.
const resolveScript = `if [ "$2" != keep-last ]; then exec realpath -m -- "$1"; fi
d=$(dirname -- "$1") b=$(basename -- "$1")
[ -L "$d/$b" ] && exit 3
d=$(realpath -m -- "$d") && printf '%s/%s\n' "${d%/}" "$b"`

// pathChanged is the exit status of a file tool's command whose path is no
// longer the one the guest resolved it to: a symbolic link appeared on its
// way after rules judged it.
const pathChanged = 9

// stillResolved exits with pathChanged unless no symbolic link lies on the
// way to the path in $1, the last component included.
var stillResolved = fmt.Sprintf(`[ "$(realpath -m -- "$1")" = "$1" ] || exit %d; `, pathChanged)

// canonicalPath returns p as the guest resolves it, with no symbolic link
// left on its way, or with its last component kept as named for keepLast.
// It reports false when the guest cannot resolve p, as for a loop of links,
// and fails with an *InvalidError when p resolves outside fileRoots or, for
// keepLast, names a link. Any other error ends the task.
func (env *taskEnv) canonicalPath(ctx context.Context, p string, keepLast bool) (string, bool, error) {
	mode := "follow-last"
	if keepLast {
		mode = "keep-last"
	}

	resolveCtx, cancel := context.WithTimeout(ctx, fileTimeout)
	defer cancel()

	// The path is read as the guest answered it: masked, a vault value in
	// it would name another path, which rules would judge and the call reach.
	status, out, err := env.exec(resolveCtx, fileShell(resolveScript, p, mode))

	switch {
	case endsTask(ctx, err):
		return "", false, err
	case err != nil:
		return "", false, nil
	case status == 3:
		return "", false, &port.InvalidError{Field: "path", Reason: "names a symbolic link, which a write never follows; write to the file it names"}
	case status != 0:
		return "", false, nil
	}

	return resolvedPath(strings.TrimSuffix(out.raw(), "\n"))
}

// resolvedPath checks the path the guest resolved one to: false when it is
// not absolute and clean, as when the guest answered something else, and an
// *InvalidError when it lies outside fileRoots.
func resolvedPath(p string) (string, bool, error) {
	switch {
	case !path.IsAbs(p) || path.Clean(p) != p:
		return "", false, nil
	case checkFilePath(p) != nil:
		return "", false, &port.InvalidError{Field: "path", Reason: "leads through a symbolic link outside /home/ubuntu and /workspace"}
	default:
		return p, true, nil
	}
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
	describe: func(a readFilesArgs) (string, string) {
		if a.Action == fileList {
			return "List a folder", a.Path
		}

		return "Read a file", a.Path
	},
	resolve: func(ctx context.Context, env *taskEnv, a readFilesArgs) (readFilesArgs, bool, error) {
		resolved, ok, err := env.canonicalPath(ctx, a.Path, false)
		if ok {
			a.Path = resolved
		}

		return a, ok, err
	},
	run: func(ctx context.Context, env *taskEnv, a readFilesArgs) (toolResult, error) {
		script := stillResolved + `ls -la -- "$1"`
		if a.Action == fileRead {
			script = stillResolved + `cat -- "$1"`
		}

		ctx, cancel := context.WithTimeout(ctx, fileTimeout)
		defer cancel()

		status, out, err := env.run(ctx, fileShell(script, a.Path))

		switch {
		case err != nil:
			return toolResult{}, err
		case status == pathChanged:
			return toolResult{}, errPathChanged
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
// making the folders on the way. It exits with pathChanged when a symbolic
// link now lies on the way to that file, or is the file.
var writeScript = fmt.Sprintf(`d=$(dirname -- "$1"); { [ "$(realpath -m -- "$d")" = "$d" ] && [ ! -L "$1" ]; } || exit %d; `, pathChanged) +
	`mkdir -p -- "$d" && printf '%s' "$2" > "$1"`

// errPathChanged fails a file call whose path a symbolic link redirected
// after rules judged it.
var errPathChanged = errors.New("a symbolic link now leads the path elsewhere than when the call was checked; call it again")

var writeFileTool = typedTool[writeFileArgs]{
	Name:        "write_file",
	Description: "Write a text file on the computer, under /home/ubuntu or /workspace, replacing what it held.",
	Effect:      port.EffectWrite,
	run: func(ctx context.Context, env *taskEnv, a writeFileArgs) (toolResult, error) {
		ctx, cancel := context.WithTimeout(ctx, fileTimeout)
		defer cancel()

		status, out, err := env.run(ctx, fileShell(writeScript, a.Path, a.Content))

		switch {
		case err != nil:
			return toolResult{}, err
		case status == pathChanged:
			return toolResult{}, errPathChanged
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
	resolve: func(ctx context.Context, env *taskEnv, a writeFileArgs) (writeFileArgs, bool, error) {
		resolved, ok, err := env.canonicalPath(ctx, a.Path, true)
		if ok {
			a.Path = resolved
		}

		return a, ok, err
	},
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

	status, current, err := env.run(readCtx, fileShell(readScript, a.Path))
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
