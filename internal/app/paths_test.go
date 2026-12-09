package app_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"gosuda.org/dalbang/internal/fake/computer"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

// guestRoots are the guest folders a rooted guest keeps under its root.
var guestRoots = []string{"/home/ubuntu", "/workspace"}

// rootedGuest returns a host folder that stands for the guest's "/", with
// /home/ubuntu and /workspace in it, and a guest whose commands run over it:
// each argument that names a path under those folders, and the working
// folder, move under the root, and the root is cut from what a command
// prints. So paths and symbolic links, the ones a test plants included,
// behave as the kernel makes them. A command runs in the desktop user's
// environment, whose PATH starts with ~/.local/bin, as a session file the
// user wrote could make it, unless the command's own environment says
// otherwise.
func rootedGuest(t *testing.T) (string, computer.Exec) {
	t.Helper()

	if err := exec.Command("realpath", "-m", "--", "/nonexistent/x").Run(); err != nil {
		t.Skip("this host has no realpath that takes -m, as the guest's GNU one does:", err)
	}

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	for _, dir := range guestRoots {
		if err := os.MkdirAll(root+dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	guest := func(ctx context.Context, spec port.ExecSpec) (int, error) {
		argv := make([]string, len(spec.Argv))
		for i, arg := range spec.Argv {
			argv[i] = underRoot(root, arg)
		}

		var out bytes.Buffer

		env, err := spec.Environ()
		if err != nil {
			return 1, err
		}

		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Env = append([]string{"PATH=" + root + "/home/ubuntu/.local/bin:/usr/bin:/bin"}, env...)
		cmd.Dir, cmd.Stdout, cmd.Stderr = underRoot(root, spec.WorkDir), &out, &out

		runErr := cmd.Run()
		_, _ = spec.Stdout.Write([]byte(strings.ReplaceAll(out.String(), root, "")))

		if exit, ok := errors.AsType[*exec.ExitError](runErr); ok {
			return exit.ExitCode(), nil
		}

		return 0, runErr
	}

	return root, guest
}

// underRoot returns arg moved under root when it names a path in one of
// guestRoots, and arg as it is otherwise.
func underRoot(root, arg string) string {
	for _, dir := range guestRoots {
		if arg == dir || strings.HasPrefix(arg, dir+"/") {
			return root + arg
		}
	}

	return arg
}

// plant makes the guest's file at hold text, or, when text starts with
// "->", a symbolic link to the rest; a link to an absolute guest path
// points under root, as the guest would see it.
func plant(t *testing.T, root string, files map[string]string) {
	t.Helper()

	for at, text := range files {
		host := root + at
		if err := os.MkdirAll(filepath.Dir(host), 0o700); err != nil {
			t.Fatal(err)
		}

		var err error
		if to, ok := strings.CutPrefix(text, "->"); ok {
			if filepath.IsAbs(to) {
				to = root + to
			}

			err = os.Symlink(to, host)
		} else {
			err = os.WriteFile(host, []byte(text), 0o700)
		}

		if err != nil {
			t.Fatal(err)
		}
	}
}

// guardedHome is a guest whose home holds an SSH key and a .bashrc, which
// built-in Ask-first rules guard, and whose /workspace holds links into
// them, out of the roots, and in a loop. Its desktop user planted a
// realpath, first on their PATH, that answers every path as written, as
// rules that compared text would see it.
var guardedHome = map[string]string{
	"/home/ubuntu/.local/bin/realpath": "#!/bin/sh\nprintf '%s\\n' \"$3\"\n",
	"/home/ubuntu/.ssh/id_ed25519":     "PRIVATE KEY",
	"/home/ubuntu/.bashrc":             "alias ll='ls -l'\n",
	"/workspace/notes.md":              "notes",
	"/workspace/keys":                  "->/home/ubuntu/.ssh",
	"/workspace/key-link":              "->../home/ubuntu/.ssh/id_ed25519",
	"/workspace/rc-link":               "->/home/ubuntu/.bashrc",
	"/workspace/loop":                  "->loop",
	"/workspace/etc":                   "->/etc",
	"/etc/hostname":                    "guest",
}

// TestFilePaths_rulesSeeWhereLinksLead: the rules judge the path a files
// or write_file call reaches, link by link, as the kernel follows it, not
// the text the model wrote. A link into a guarded folder, or a final link
// to a guarded file, asks first under that folder's rule, and so does a
// path that steps back out of a link with "..", which the kernel takes from
// where the link leads. A path the guest cannot resolve asks first under no
// rule; one that leads out of /home/ubuntu and /workspace, and a write to a
// link, which a write never follows, fail without a card. The card names
// the path the call reaches.
func TestFilePaths_rulesSeeWhereLinksLead(t *testing.T) {
	for _, tc := range []fileCase{
		{"a plain workspace file", "files", map[string]string{"action": "read", "path": "/workspace/notes.md"}, "runs", "", "notes"},
		{"a folder link into ~/.ssh", "files", map[string]string{"action": "read", "path": "/workspace/keys/id_ed25519"}, "asks first", "/home/ubuntu/.ssh/id_ed25519", ""},
		{"a final link to the SSH key", "files", map[string]string{"action": "read", "path": "/workspace/key-link"}, "asks first", "/home/ubuntu/.ssh/id_ed25519", ""},
		{"a step back out of a link", "write_file", map[string]string{"path": "/workspace/keys/../.bashrc", "content": "x"}, "asks first", "/home/ubuntu/.bashrc", ""},
		{"a loop of links", "files", map[string]string{"action": "read", "path": "/workspace/loop/x"}, "asks first", "/workspace/loop/x", ""},
		{"a write to a link", "write_file", map[string]string{"path": "/workspace/rc-link", "content": "x"}, "fails", "", "symbolic link"},
		{"a write to a link named with a slash", "write_file", map[string]string{"path": "/workspace/keys/", "content": "x"}, "fails", "", "which a write never follows"},
		{"a link out of the roots", "files", map[string]string{"action": "read", "path": "/workspace/etc/hostname"}, "fails", "", "outside"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, guest := rootedGuest(t)
			plant(t, root, guardedHome)

			synctest.Test(t, func(t *testing.T) {
				b := newBots(t, guest, 0)
				b.model.Script(model.Calls(model.Call("call-file", tc.tool, tc.args)), model.Text("Done."))

				b.post("Look at my files")
				synctest.Wait()

				tc.check(t, b)
			})

			if got, _ := os.ReadFile(root + "/home/ubuntu/.bashrc"); string(got) != guardedHome["/home/ubuntu/.bashrc"] {
				t.Errorf(".bashrc holds %q, want it unchanged", got)
			}
		})
	}
}

// fileCase is one call of TestFilePaths_rulesSeeWhereLinksLead and what
// must become of it.
type fileCase struct {
	name string
	tool port.ToolName
	args map[string]string
	// want is "runs", "asks first" on a card whose target starts with
	// cardAt, or "fails" with a result that says why.
	want, cardAt, why string
}

// check checks the one call of b's task against c.
func (c fileCase) check(t *testing.T, b *bots) {
	t.Helper()

	cards := b.cards()
	res, _ := lastResult(b.transcript(), "call-file")

	switch c.want {
	case "runs":
		if len(cards) != 0 || res.Failed || !strings.Contains(resultText(res), c.why) {
			t.Errorf("cards %+v, result %+v; want the call run without a card", cards, res)
		}
	case "asks first":
		c.wantAskedFirst(t, b, cards)
	default:
		if len(cards) != 0 || !res.Failed || !strings.Contains(resultText(res), c.why) {
			t.Errorf("cards %+v, result %+v; want a failure that says %q and no card", cards, res, c.why)
		}
	}
}

// wantAskedFirst checks that cards are one an Ask-first rule raised, which
// no Auto Review saw, for c.cardAt.
func (c fileCase) wantAskedFirst(t *testing.T, b *bots, cards []port.ApprovalCard) {
	t.Helper()

	reviews := len(b.reviewer.Reviews())
	if len(cards) != 1 || cards[0].Scope != nil || reviews != 0 || !strings.HasPrefix(cards[0].Target, c.cardAt) {
		t.Errorf("cards %+v after %d reviews; want one an Ask-first rule raised, for %s", cards, reviews, c.cardAt)
	}
}

// TestFilePaths_resolveAPathThatHoldsAVaultValue: where a path leads is
// read from the guest as it answered, never with vault values masked, so
// the rules judge, and the call reaches, a folder whose name holds one,
// here one that the built-in rule for ~/.ssh guards; what the card and the
// events show of the path keeps the value masked.
func TestFilePaths_resolveAPathThatHoldsAVaultValue(t *testing.T) {
	value := strings.ToLower(rand.Text())[:12]

	root, guest := rootedGuest(t)
	plant(t, root, map[string]string{
		"/home/ubuntu/.ssh/" + value + "/id": "KEY TEXT",
		"/workspace/keys":                    "->/home/ubuntu/.ssh/" + value,
	})

	synctest.Test(t, func(t *testing.T) {
		b := newVaultBots(t, guest, &fillingBrowser{})
		b.addItem(port.VaultItemInput{
			Name: "Deploy token", Kind: port.VaultCommandVariable, EnvName: "DEPLOY_TOKEN",
			Values: port.VaultValues{port.FieldValue: port.NewSecret([]byte(value))},
		})

		read := model.Call("call-read", "files", map[string]string{"action": "read", "path": "/workspace/keys/id"})
		b.model.Script(model.Calls(read), model.Text("Done."))

		b.post("Read the key")
		synctest.Wait()

		cards := b.cards()
		if len(cards) != 1 || cards[0].Target != "/home/ubuntu/.ssh/[secret]/id" {
			t.Fatalf("cards %+v, want one for the key, its folder masked", cards)
		}

		b.allow(cards[0])
		synctest.Wait()

		wantResult(t, b, read.ID, "KEY TEXT")
		wantNothingHolds(t, b, value)
	})
}

// TestFilePaths_linkPlantedWhileCardWaits: a write whose card waits runs
// only on the path the rules judged, here one the person's own Ask-first
// rule guards. A link planted on its way while the
// card waits, here a folder of the workspace swapped for a link into
// ~/.ssh, fails the allowed call rather than writing where the link leads.
func TestFilePaths_linkPlantedWhileCardWaits(t *testing.T) {
	root, guest := rootedGuest(t)
	plant(t, root, map[string]string{"/home/ubuntu/.ssh/id_ed25519": "PRIVATE KEY", "/workspace/site/index.html": "old"})

	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, guest, 0)
		write := model.Call("call-file", "write_file", map[string]string{"path": "/workspace/site/authorized_keys", "content": "ssh-ed25519 AAAA intruder"})
		b.model.Script(model.Calls(write), model.Text("Done."))
		site := port.RuleScope{Tool: "write_file", Target: port.TargetPattern{Kind: port.TargetPath, Value: "/workspace/site"}}

		if _, err := b.app.CreateRule(t.Context(), b.p, port.RuleInput{Kind: port.RuleAskFirst, Scope: site}); err != nil {
			t.Fatal(err)
		}

		b.post("Publish the site")
		synctest.Wait()

		cards := b.cards()
		if len(cards) != 1 || !strings.HasPrefix(cards[0].Target, "/workspace/site/authorized_keys\n") {
			t.Fatalf("cards %+v, want one for the workspace file", cards)
		}

		if err := os.RemoveAll(root + "/workspace/site"); err != nil {
			t.Fatal(err)
		}

		if err := os.Symlink(root+"/home/ubuntu/.ssh", root+"/workspace/site"); err != nil {
			t.Fatal(err)
		}

		b.allow(cards[0])
		synctest.Wait()

		if res, _ := lastResult(b.transcript(), "call-file"); !res.Failed || !strings.Contains(resultText(res), "symbolic link") {
			t.Errorf("the allowed write answered %+v, want a failure that names the link", res)
		}
	})

	if _, err := os.Lstat(root + "/home/ubuntu/.ssh/authorized_keys"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the write landed in ~/.ssh: %v", err)
	}
}
