package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gosuda.org/dalbang/internal/app/approval"
	"gosuda.org/dalbang/internal/port"
)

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
	// A command can open a connection, and carry out what it reads.
	Effect: port.EffectExternal,
	// Its output can carry the text of files and pages.
	Untrusted: true,
	effect:    shellEffect,
	describe:  func(a shellArgs) (string, string) { return "Run a command", a.Command },
	runGranted: func(ctx context.Context, env *taskEnv, a shellArgs, g granted) (toolResult, error) {
		return runShell(ctx, env, rootShellArgs{shellArgs: a}, g)
	},
	vaultItem: func(a shellArgs) port.VaultItemName { return a.Variable },
}

// rootShellArgs are the shell tool's arguments on a computer whose team
// allows root commands.
type rootShellArgs struct {
	shellArgs

	AsRoot bool `json:"as_root,omitempty"`
}

func (rootShellArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"command":{"type":"string","description":"A bash command line, run as the desktop user in /home/ubuntu, or as root with as_root."},"timeout_seconds":{"type":"integer","minimum":1,"maximum":600,"description":"Kill the command after this many seconds; 60 when left out."},"variable":{"type":"string","description":"The name of a command variable in the vault. The command gets its value in the environment variable the vault names, and you never see it; the owner allows such a command first."},"as_root":{"type":"boolean","description":"Run the command as root, as your team allows. A person approves every such command first."}},"required":["command"],"additionalProperties":false}`)
}

// rootShellTool is the shell tool that toolsFor offers in place of
// shellTool when the owner's team allows root commands. A command as root
// is always gated: it asks a person, whatever the rules and Auto Review
// say, since guest root reads the screen password and can trace the
// browser user.
var rootShellTool = typedTool[rootShellArgs]{
	Name:        shellTool.Name,
	Description: "Run a bash command on the computer, as the desktop user or as root, and get its exit status and output.",
	Effect:      shellTool.Effect,
	Untrusted:   shellTool.Untrusted,
	effect: func(a rootShellArgs) port.EffectClass {
		if a.AsRoot {
			return port.EffectGated
		}

		return shellEffect(a.shellArgs)
	},
	describe: func(a rootShellArgs) (string, string) {
		if a.AsRoot {
			return "Run a command as root", a.Command
		}

		return shellTool.describe(a.shellArgs)
	},
	runGranted: runShell,
	vaultItem:  func(a rootShellArgs) port.VaultItemName { return a.Variable },
}

// shellFor is the shell tool of an owner whose team allows root commands
// when rootCommands is set: the one that takes as_root.
func shellFor(rootCommands bool) tool {
	if rootCommands {
		return rootShellTool
	}

	return shellTool
}

func shellEffect(a shellArgs) port.EffectClass {
	if approval.ShellAsksFirst(a.Command) {
		return port.EffectGated
	}

	return port.EffectExternal
}

// runShell runs a's command, as root when a.AsRoot is set, and returns its
// exit status and output.
func runShell(ctx context.Context, env *taskEnv, a rootShellArgs, g granted) (toolResult, error) {
	timeout := defaultShellTimeout
	if a.TimeoutSeconds > 0 {
		timeout = time.Duration(a.TimeoutSeconds) * time.Second
	}

	var secrets []port.SecretVar

	if a.Variable != "" {
		secret, err := env.commandVariable(ctx, a.Variable, g)
		if err != nil {
			return toolResult{}, err
		}

		secrets = append(secrets, secret)
	}

	spec := port.ExecSpec{Argv: []string{"bash", "-lc", a.Command}}

	switch {
	case a.AsRoot:
		spec = rootShell(a.Command, secrets)
	case len(secrets) > 0:
		spec = secretShell(a.Command, secrets[0])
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
}

// rootUser is the guest user a root command runs as.
const rootUser = "root"

// rootShell is the spec of command run as root, in root's home, with
// secrets in its environment. A person allowed the command alone, so
// nothing the desktop user can write runs as root with it: as for
// secretShell, bash reads no start-up file and programs come from
// systemPath only.
func rootShell(command string, secrets []port.SecretVar) port.ExecSpec {
	return port.ExecSpec{
		Argv:    []string{"/bin/bash", "--noprofile", "--norc", "-c", command},
		Env:     []string{"PATH=" + systemPath, "BASH_ENV=", "ENV=", "HOME=/root"},
		Secrets: secrets,
		User:    rootUser,
	}
}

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
