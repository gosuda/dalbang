package app_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/computer"
	"gosuda.org/dalbang/internal/fake/memrepo"
	"gosuda.org/dalbang/internal/port"
)

// guestTree is a guest's root directory on this host, with /home/ubuntu,
// /workspace and, outside both, /etc, which holds a random marker as a
// file's bytes and in a file's name.
type guestTree struct {
	root   string
	marker string
}

func newGuestTree(t *testing.T) guestTree {
	t.Helper()

	if runtime.GOOS != "linux" {
		t.Skip("the guest's file program walks with O_PATH, which only Linux has")
	}

	g := guestTree{root: t.TempDir(), marker: strings.ToLower(rand.Text())}
	for _, dir := range []string{"home/ubuntu", "workspace", "etc"} {
		g.mkdir(t, dir)
	}

	g.write(t, "etc/passwd", g.marker)
	g.write(t, "etc/"+g.marker+".txt", "")

	return g
}

func (g guestTree) host(guest string) string {
	return filepath.Join(g.root, filepath.FromSlash(guest))
}

func (g guestTree) mkdir(t *testing.T, guest string) {
	t.Helper()

	if err := os.MkdirAll(g.host(guest), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (g guestTree) write(t *testing.T, guest, content string) {
	t.Helper()

	if err := os.WriteFile(g.host(guest), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (g guestTree) link(t *testing.T, guest, target string) {
	t.Helper()

	if err := os.Symlink(target, g.host(guest)); err != nil {
		t.Fatal(err)
	}
}

// contents returns every file under the guest directory dir by its path,
// with its bytes, or a link's target, never following a link.
func (g guestTree) contents(t *testing.T, dir string) map[string]string {
	t.Helper()

	got := map[string]string{}

	err := filepath.WalkDir(g.host(dir), func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			got[p] = "link to " + target

			return err
		case d.IsDir():
			got[p] = "dir"

			return nil
		default:
			data, err := os.ReadFile(p)
			got[p] = string(data)

			return err
		}
	})
	if err != nil {
		t.Fatal(err)
	}

	return got
}

// guestDir returns an Exec that runs each command on this host as the guest
// would, in a guest whose root directory is the host directory root: the
// command starts in its WorkDir under root, with the host's environment and
// its own over it, and its standard input and output. It runs as the user
// that runs the test, and Argv names host programs, as /usr/bin/python3.
func guestDir(root string) computer.Exec {
	return func(ctx context.Context, spec port.ExecSpec) (int, error) {
		env, err := spec.Environ()
		if err != nil {
			return -1, err
		}

		cmd := exec.CommandContext(ctx, spec.Argv[0], spec.Argv[1:]...)
		cmd.Dir = filepath.Join(root, filepath.FromSlash(spec.WorkDir))
		cmd.Env = append(cmd.Environ(), env...)
		cmd.Stdout, cmd.Stderr = spec.Stdout, spec.Stderr

		// As the port asks, the command's input closes once the command has
		// exited, which ends a Read of it under way.
		var feed sync.WaitGroup

		if spec.Stdin != nil {
			stdin, err := cmd.StdinPipe()
			if err != nil {
				return -1, err
			}

			feed.Go(func() {
				_, _ = io.Copy(stdin, spec.Stdin)
				_ = stdin.Close()
			})
		}

		err = cmd.Run()

		if spec.Stdin != nil {
			_ = spec.Stdin.Close()
		}

		feed.Wait()

		exited, ok := errors.AsType[*exec.ExitError](err)

		switch {
		case ctx.Err() != nil:
			return -1, context.Cause(ctx)
		case ok:
			return exited.ExitCode(), nil
		default:
			return 0, err
		}
	}
}

// filesRig is a rig whose computers' root directory is g's, with ada's
// computer Ready.
func filesRig(t *testing.T, g guestTree) (*rig, port.Principal) {
	t.Helper()

	r := newRigWith(t, guestDir(g.root), app.Agent{})
	ada := r.person("ada")
	r.wake(ada)

	return r, ada
}

func readAll(t *testing.T, r *rig, p port.Principal, file port.GuestPath) ([]byte, port.FileEntry, error) {
	t.Helper()

	entry, rc, err := r.app.OpenFile(t.Context(), p, file)
	if err != nil {
		return nil, entry, err
	}
	defer rc.Close()

	data, err := io.ReadAll(rc)

	return data, entry, err
}

// TestFiles_neverFollowsALink: links planted in both directories, at the
// end of a path and in its middle, relative and absolute, lead to /etc,
// whose marker then never shows in a listing or a file's bytes, and which
// no upload changes.
func TestFiles_neverFollowsALink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGuestTree(t)
		g.link(t, "workspace/up", "../etc")
		g.link(t, "workspace/abs", g.host("etc"))
		g.link(t, "workspace/pw", "../etc/passwd")
		g.mkdir(t, "home/ubuntu/deep")
		g.link(t, "home/ubuntu/deep/root", "../../..")

		r, ada := filesRig(t, g)
		outside := g.contents(t, "etc")

		paths := []port.GuestPath{
			"/workspace/up", "/workspace/up/passwd", "/workspace/abs", "/workspace/abs/passwd", "/workspace/pw",
			"/home/ubuntu/deep/root", "/home/ubuntu/deep/root/etc", "/home/ubuntu/deep/root/etc/passwd",
		}

		for _, path := range paths {
			entries, _ := r.app.ListFiles(t.Context(), ada, path)
			for _, e := range entries {
				if strings.Contains(string(e.Path), g.marker) {
					t.Errorf("ListFiles(%s) shows %s, inside /etc", path, e.Path)
				}
			}

			if data, _, _ := readAll(t, r, ada, path); bytes.Contains(data, []byte(g.marker)) {
				t.Errorf("OpenFile(%s) read /etc/passwd", path)
			}
		}

		// An upload onto a link replaces the link, so those go last, the
		// deepest path first, while the links above it still stand.
		for _, path := range paths {
			_, _ = r.app.UploadFile(t.Context(), ada, path+"/new", io.NopCloser(strings.NewReader("overwritten")))
		}

		for _, path := range slices.Backward(paths) {
			_, _ = r.app.UploadFile(t.Context(), ada, path, io.NopCloser(strings.NewReader("overwritten")))
		}

		if after := g.contents(t, "etc"); !maps.Equal(after, outside) {
			t.Errorf("uploads through links changed /etc: %v, was %v", after, outside)
		}
	})
}

// TestListFiles_showsEachEntryAsItIs: a listing holds each entry of the
// directory, by name, with the kind, size and mtime the host's lstat gives,
// a link as a link; a name that is not UTF-8 is left out.
func TestListFiles_showsEachEntryAsItIs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGuestTree(t)
		g.write(t, "home/ubuntu/b.txt", "some text")
		g.write(t, "home/ubuntu/a\nline.md", "")
		g.mkdir(t, "home/ubuntu/projects")
		g.link(t, "home/ubuntu/latest", "projects")

		// Some file systems refuse such a name; the listing has nothing to
		// leave out then.
		_ = os.WriteFile(g.host("home/ubuntu/bad\xff"), nil, 0o644)

		r, ada := filesRig(t, g)

		entries, err := r.app.ListFiles(t.Context(), ada, port.HomeDir)
		if err != nil {
			t.Fatalf("ListFiles: %v", err)
		}

		names := []string{"a\nline.md", "b.txt", "latest", "projects"}
		kinds := []port.FileKind{port.FileRegular, port.FileRegular, port.FileLink, port.FileDir}

		if len(entries) != len(names) {
			t.Fatalf("ListFiles = %v, want the entries %q", entries, names)
		}

		for i, e := range entries {
			info, err := os.Lstat(g.host("home/ubuntu/" + names[i]))
			if err != nil {
				t.Fatal(err)
			}

			want := port.FileEntry{Path: port.GuestPath("/home/ubuntu/" + names[i]), Kind: kinds[i], Size: info.Size(), ModTime: info.ModTime()}
			if e.Path != want.Path || e.Kind != want.Kind || e.Size != want.Size || !e.ModTime.Equal(want.ModTime) {
				t.Errorf("entry %d = %+v, want %+v", i, e, want)
			}
		}
	})
}

// TestOpenFile_readsTheFileWhole: OpenFile gives the file's entry and
// exactly its bytes.
func TestOpenFile_readsTheFileWhole(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGuestTree(t)
		content := rand.Text() + strings.Repeat("x", 300<<10) + rand.Text()
		g.write(t, "workspace/report.md", content)

		r, ada := filesRig(t, g)

		data, entry, err := readAll(t, r, ada, "/workspace/report.md")
		if err != nil || string(data) != content {
			t.Fatalf("OpenFile read %d bytes, %v; want the file's %d", len(data), err, len(content))
		}

		info, err := os.Stat(g.host("workspace/report.md"))
		if err != nil {
			t.Fatal(err)
		}

		if entry.Path != "/workspace/report.md" || entry.Kind != port.FileRegular || entry.Size != info.Size() || !entry.ModTime.Equal(info.ModTime()) {
			t.Errorf("entry %+v, want the host's size %d and mtime %v", entry, info.Size(), info.ModTime())
		}
	})
}

// TestHibernate_waitsForAnOpenFile: a file opened and not read holds a
// guest command; hibernating ends it before the checkpoint, which then
// succeeds, and the reader fails.
func TestHibernate_waitsForAnOpenFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGuestTree(t)
		g.write(t, "workspace/big.bin", strings.Repeat("y", 4<<20))

		r, ada := filesRig(t, g)

		_, rc, err := r.app.OpenFile(t.Context(), ada, "/workspace/big.bin")
		if err != nil {
			t.Fatalf("OpenFile: %v", err)
		}
		defer rc.Close()

		wantState(t, "hibernate", r.hibernate(ada), to(port.StateHibernated))

		if r.record(ada.Account.ID).Checkpoint == "" {
			t.Error("the hibernation saved no checkpoint: a guest command of the open file still ran")
		}

		if _, err := io.ReadAll(rc); err == nil {
			t.Error("the reader of a file whose computer hibernated read to its end")
		}
	})
}

// TestHibernate_endsAnUploadWithNothingLeft: hibernating ends an upload
// whose client stalled; the upload fails as the computer left Ready, and
// neither the file nor any part of it is left in its folder, which the
// volume keeps.
func TestHibernate_endsAnUploadWithNothingLeft(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGuestTree(t)
		g.mkdir(t, "workspace/up")

		r, ada := filesRig(t, g)
		body := &stalledBody{first: []byte(strings.Repeat("u", 64<<10)), read: make(chan struct{}), closed: make(chan struct{})}

		var upload sync.WaitGroup
		defer upload.Wait()

		upload.Go(func() {
			_, err := r.app.UploadFile(t.Context(), ada, "/workspace/up/big.bin", body)
			wantCode(t, "an upload whose computer hibernated", err, port.CodeConflict)
		})

		<-body.read
		wantState(t, "hibernate", r.hibernate(ada), to(port.StateHibernated))
		upload.Wait()

		if got := g.contents(t, "workspace/up"); len(got) != 1 {
			t.Errorf("after the upload the folder holds %v, want nothing", slices.Sorted(maps.Keys(got)))
		}
	})
}

// TestHibernate_killsAnUploadThatDoesNotEnd: an upload whose guest command
// does not end when its input is cut short is killed, so hibernating does
// not wait on it for good.
func TestHibernate_killsAnUploadThatDoesNotEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stuck := func(ctx context.Context, _ port.ExecSpec) (int, error) {
			<-ctx.Done()

			return -1, context.Cause(ctx)
		}

		r := newRigWith(t, stuck, app.Agent{})
		ada := r.person("ada")
		r.wake(ada)

		body := &stalledBody{read: make(chan struct{}), closed: make(chan struct{})}

		var upload sync.WaitGroup
		defer upload.Wait()

		upload.Go(func() {
			_, err := r.app.UploadFile(t.Context(), ada, "/workspace/big.bin", body)
			wantCode(t, "an upload whose computer hibernated", err, port.CodeConflict)
		})

		synctest.Wait()
		wantState(t, "hibernate", r.hibernate(ada), to(port.StateHibernated))
	})
}

// stalledBody is an upload's body whose client sends first, then nothing,
// until the body is closed.
type stalledBody struct {
	first  []byte
	read   chan struct{}
	closed chan struct{}
	once   sync.Once
}

func (b *stalledBody) Read(p []byte) (int, error) {
	if len(b.first) > 0 {
		n := copy(p, b.first)
		b.first = b.first[n:]

		return n, nil
	}

	close(b.read)
	<-b.closed

	return 0, errStalledBodyClosed
}

func (b *stalledBody) Close() error {
	b.once.Do(func() { close(b.closed) })

	return nil
}

var errStalledBodyClosed = errors.New("the body was closed")

// TestFiles_transferKeepsTheComputerAwake: a file being read keeps its
// computer from idling out, however long the read takes.
func TestFiles_transferKeepsTheComputerAwake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// A guest whose read prints the entry of a 5-byte file, then hangs
		// until it is killed.
		hang := func(ctx context.Context, spec port.ExecSpec) (int, error) {
			_, _ = io.WriteString(spec.Stdout, "5 0 1\n")
			<-ctx.Done()

			return -1, context.Cause(ctx)
		}

		r := newRigWith(t, hang, app.Agent{})
		ada := r.person("ada")
		r.wake(ada)

		_, rc, err := r.app.OpenFile(t.Context(), ada, "/workspace/slow.bin")
		if err != nil {
			t.Fatalf("OpenFile: %v", err)
		}
		defer rc.Close()

		time.Sleep(3 * idleTimeout)
		synctest.Wait()

		if s, err := r.app.ComputerStatus(t.Context(), ada); err != nil || s.State != port.StateReady {
			t.Errorf("after three idle timeouts of a read, the computer is %+v, %v; want Ready", s, err)
		}
	})
}

// endless gives n bytes, each the low byte of its offset, then fails with
// err, or ends when err is nil.
type endless struct {
	n, off int64
	err    error
}

func (e *endless) Read(p []byte) (int, error) {
	if e.n == 0 {
		return 0, cmpOr(e.err, io.EOF)
	}

	k := min(int64(len(p)), e.n)
	for i := range p[:k] {
		p[i] = byte(e.off + int64(i))
	}

	e.n -= k
	e.off += k

	return int(k), nil
}

func cmpOr(err, otherwise error) error {
	if err != nil {
		return err
	}

	return otherwise
}

// TestUploadFile_failingLeavesTheFileAsItWas: an upload over
// MaxUploadBytes, or one whose reader fails, leaves the old bytes and no
// other file behind.
func TestUploadFile_failingLeavesTheFileAsItWas(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGuestTree(t)
		g.write(t, "workspace/data.bin", "old bytes")

		r, ada := filesRig(t, g)
		before := g.contents(t, "workspace")

		_, err := r.app.UploadFile(t.Context(), ada, "/workspace/data.bin", io.NopCloser(&endless{n: port.MaxUploadBytes + 1}))
		if invalid, ok := errors.AsType[*port.InvalidError](err); !ok || invalid.Field != "body" {
			t.Errorf("an upload over the cap failed with %v, want an InvalidError for body", err)
		}

		broken := errors.New("the client went away")
		if _, err := r.app.UploadFile(t.Context(), ada, "/workspace/data.bin", io.NopCloser(&endless{n: 3 * 64 << 10, err: broken})); !errors.Is(err, broken) {
			t.Errorf("an upload whose reader failed returned %v, want its error", err)
		}

		if after := g.contents(t, "workspace"); !maps.Equal(after, before) {
			t.Errorf("failed uploads left %v, want %v", slices.Sorted(maps.Keys(after)), slices.Sorted(maps.Keys(before)))
		}
	})
}

// TestUploadFile_replacesTheFileWhole: an upload of exactly MaxUploadBytes
// replaces the file with its bytes and leaves no other file behind.
func TestUploadFile_replacesTheFileWhole(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGuestTree(t)
		g.write(t, "workspace/data.bin", "old bytes")

		r, ada := filesRig(t, g)
		before := g.contents(t, "workspace")

		entry, err := r.app.UploadFile(t.Context(), ada, "/workspace/data.bin", io.NopCloser(&endless{n: port.MaxUploadBytes}))
		if err != nil {
			t.Fatalf("an upload of exactly the cap: %v", err)
		}

		data, err := os.ReadFile(g.host("workspace/data.bin"))
		if err != nil {
			t.Fatal(err)
		}

		want, _ := io.ReadAll(&endless{n: port.MaxUploadBytes})
		if sha256.Sum256(data) != sha256.Sum256(want) || entry.Size != port.MaxUploadBytes || entry.Path != "/workspace/data.bin" {
			t.Errorf("the upload wrote %d other bytes and answered %+v", len(data), entry)
		}

		if got := slices.Sorted(maps.Keys(g.contents(t, "workspace"))); !slices.Equal(got, slices.Sorted(maps.Keys(before))) {
			t.Errorf("after the upload the workspace holds %v, want only the file", got)
		}
	})
}

// TestFiles_refusesWhatTheUseCannotDo: each use case answers a path it
// cannot use with the code the port gives it.
func TestFiles_refusesWhatTheUseCannotDo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGuestTree(t)
		g.write(t, "workspace/file.txt", "text")
		g.mkdir(t, "workspace/dir")

		r := newRigWith(t, guestDir(g.root), app.Agent{})
		ada := r.person("ada")

		_, err := r.app.ListFiles(t.Context(), ada, port.WorkspaceDir)
		wantCode(t, "a listing before the computer is Ready", err, port.CodeConflict)

		r.wake(ada)

		_, err = r.app.ListFiles(t.Context(), ada, "/workspace/missing")
		wantCode(t, "a listing of nothing", err, port.CodeNotFound)
		_, err = r.app.ListFiles(t.Context(), ada, "/workspace/file.txt")
		wantCode(t, "a listing of a file", err, port.CodeConflict)
		_, err = r.app.ListFiles(t.Context(), ada, "/etc")
		wantCode(t, "a listing outside the two directories", err, port.CodeInvalid)

		_, _, err = r.app.OpenFile(t.Context(), ada, "/workspace/missing")
		wantCode(t, "a read of nothing", err, port.CodeNotFound)
		_, _, err = r.app.OpenFile(t.Context(), ada, "/workspace/dir")
		wantCode(t, "a read of a directory", err, port.CodeConflict)
		_, _, err = r.app.OpenFile(t.Context(), ada, "/workspace/../etc/passwd")
		wantCode(t, "a read of an unclean path", err, port.CodeInvalid)

		_, err = r.app.UploadFile(t.Context(), ada, "/workspace/dir", io.NopCloser(strings.NewReader("x")))
		wantCode(t, "an upload onto a directory", err, port.CodeConflict)
		_, err = r.app.UploadFile(t.Context(), ada, "/workspace/missing/new.txt", io.NopCloser(strings.NewReader("x")))
		wantCode(t, "an upload into no directory", err, port.CodeConflict)

		if _, err := os.Stat(g.host("workspace/missing")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("an upload into no directory made it: %v", err)
		}
	})
}

// TestFiles_refusesWhatTheDesktopUserMayNotReach: a directory the desktop
// user may not read or write answers forbidden.
func TestFiles_refusesWhatTheDesktopUserMayNotReach(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads and writes every directory")
	}

	synctest.Test(t, func(t *testing.T) {
		g := newGuestTree(t)
		g.mkdir(t, "workspace/locked")

		if err := os.Chmod(g.host("workspace/locked"), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(g.host("workspace/locked"), 0o755) })

		r, ada := filesRig(t, g)

		_, err := r.app.ListFiles(t.Context(), ada, "/workspace/locked")
		wantCode(t, "a listing the desktop user may not read", err, port.CodeForbidden)
		_, err = r.app.UploadFile(t.Context(), ada, "/workspace/locked/new.txt", io.NopCloser(strings.NewReader("x")))
		wantCode(t, "an upload the desktop user may not write", err, port.CodeForbidden)
	})
}

// TestUploadFile_refusesADirectoryTheUserMayNotSearch: an upload into a
// directory the desktop user may open but not search answers forbidden.
func TestUploadFile_refusesADirectoryTheUserMayNotSearch(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads and writes every directory")
	}

	synctest.Test(t, func(t *testing.T) {
		g := newGuestTree(t)
		g.mkdir(t, "workspace/shut")

		if err := os.Chmod(g.host("workspace/shut"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(g.host("workspace/shut"), 0o755) })

		r, ada := filesRig(t, g)

		_, err := r.app.UploadFile(t.Context(), ada, "/workspace/shut/f.txt", io.NopCloser(strings.NewReader("x")))
		wantCode(t, "an upload into a directory the desktop user may not search", err, port.CodeForbidden)
	})
}

// TestListFiles_refusesADirectoryTheUserMayNotSearch: the names of a
// directory the desktop user may read but not search show, but not what
// each is, so its listing answers forbidden.
func TestListFiles_refusesADirectoryTheUserMayNotSearch(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads and writes every directory")
	}

	synctest.Test(t, func(t *testing.T) {
		g := newGuestTree(t)
		g.mkdir(t, "workspace/names")
		g.write(t, "workspace/names/a.txt", "text")

		if err := os.Chmod(g.host("workspace/names"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(g.host("workspace/names"), 0o755) })

		r, ada := filesRig(t, g)

		_, err := r.app.ListFiles(t.Context(), ada, "/workspace/names")
		wantCode(t, "a listing of a directory the desktop user may not search", err, port.CodeForbidden)
	})
}

// TestFiles_passesADirectoryTheUserMaySearchOnly: a directory on the way
// that the desktop user may search but not list stands in the way of
// neither a read nor an upload, as it stands in the way of no command the
// user runs; only its listing answers forbidden.
func TestFiles_passesADirectoryTheUserMaySearchOnly(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads and writes every directory")
	}

	synctest.Test(t, func(t *testing.T) {
		g := newGuestTree(t)
		g.mkdir(t, "workspace/drop")
		g.write(t, "workspace/drop/a.txt", "inside")

		if err := os.Chmod(g.host("workspace/drop"), 0o311); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(g.host("workspace/drop"), 0o755) })

		r, ada := filesRig(t, g)

		_, f, err := r.app.OpenFile(t.Context(), ada, "/workspace/drop/a.txt")
		if err != nil {
			t.Fatalf("a read through a search-only directory: %v", err)
		}

		got, err := io.ReadAll(f)
		_ = f.Close()

		if err != nil || string(got) != "inside" {
			t.Errorf("the read gave %q, %v; want the file's text", got, err)
		}

		if _, err := r.app.UploadFile(t.Context(), ada, "/workspace/drop/b.txt", io.NopCloser(strings.NewReader("new"))); err != nil {
			t.Errorf("an upload into a search-only directory: %v", err)
		}

		if got, err := os.ReadFile(g.host("workspace/drop/b.txt")); err != nil || string(got) != "new" {
			t.Errorf("the upload left %q, %v; want the bytes sent", got, err)
		}

		_, err = r.app.ListFiles(t.Context(), ada, "/workspace/drop")
		wantCode(t, "a listing the desktop user may not read", err, port.CodeForbidden)
	})
}

// TestFiles_refusesANameNoFileCanHave: a path with a name over 255 bytes,
// which no file on the guest's Linux can have, is the client's mistake and
// answers invalid in every use case.
func TestFiles_refusesANameNoFileCanHave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, ada := filesRig(t, newGuestTree(t))
		long := port.GuestPath("/workspace/" + strings.Repeat("a", 256))

		_, err := r.app.ListFiles(t.Context(), ada, long)
		wantCode(t, "a listing of a name over 255 bytes", err, port.CodeInvalid)
		_, _, err = r.app.OpenFile(t.Context(), ada, long)
		wantCode(t, "a read of a name over 255 bytes", err, port.CodeInvalid)
		_, err = r.app.UploadFile(t.Context(), ada, long, io.NopCloser(strings.NewReader("x")))
		wantCode(t, "an upload to a name over 255 bytes", err, port.CodeInvalid)

		_, err = r.app.ListFiles(t.Context(), ada, port.GuestPath("/workspace/"+strings.Repeat("a", 255)))
		wantCode(t, "a listing of a name of 255 bytes", err, port.CodeNotFound)
	})
}

// TestFiles_needsAComputerBackend: on a server without one, Files fails
// with ErrNoComputerBackend.
func TestFiles_needsAComputerBackend(t *testing.T) {
	a := appWith(t, memrepo.New(), app.Computers{}, app.Agent{})

	_, err := a.ListFiles(t.Context(), port.Principal{}, port.WorkspaceDir)
	if !errors.Is(err, port.ErrNoComputerBackend) {
		t.Errorf("ListFiles without a backend = %v, want ErrNoComputerBackend", err)
	}
}
