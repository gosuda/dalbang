package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"mime"
	nethttp "net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/computer"
	"gosuda.org/dalbang/internal/out/rfb"
	"gosuda.org/dalbang/internal/port"
)

type (
	fileEntryBody struct {
		Path string `json:"path"`
		Kind string `json:"kind"`
		Size int64  `json:"size"`
	}
	fileEntriesBody struct {
		Entries []fileEntryBody `json:"entries"`
	}
)

// TestFiles_endToEnd runs Files through serve's wiring on a fake computer
// whose guest root directory is a host directory, so the real guest
// program walks a real tree: /workspace holds a link to /etc, whose
// password file the routes must never show.
func TestFiles_endToEnd(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the guest's file program walks with O_PATH, which only Linux has")
	}

	root := t.TempDir()
	secret := rand.Text()

	for _, dir := range []string{"home/ubuntu", "workspace", "etc"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(filepath.Join(root, "etc", "passwd"), []byte(secret), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink("../etc", filepath.Join(root, "workspace", "etc-link")); err != nil {
		t.Fatal(err)
	}

	host := computer.NewHost(testDesktop(), guestDir(root))
	s := startInProcess(t, t.TempDir(), app.Computers{Host: host, Screens: rfb.Dialer{}}, config{}.agent)
	_, ada := s.claim(t)
	s.change(t, ada, "wake", computerBody{State: "ready"})

	wantFilesRoutes(t, s.api, ada.AccessToken, secret)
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

// wantFilesRoutes checks the three Files routes of a server whose caller's
// computer is Ready and holds /workspace/etc-link, a link to /etc: an
// upload reads back through the listing and the download, and neither
// shows anything of /etc through the link, whose files hold secret.
func wantFilesRoutes(t *testing.T, a api, token, secret string) {
	t.Helper()

	c := filesClient{base: a.base, token: token}
	content := []byte("한국어 " + rand.Text())
	name := "보고서.txt"

	status, answer, _ := c.call(t, nethttp.MethodPut, "/workspace/"+name, content)
	if up := decodeAnswer[fileEntryBody](t, answer); status != nethttp.StatusOK || up.Size != int64(len(content)) {
		t.Fatalf("upload: %d %s, want 200 and the new file's entry", status, answer)
	}

	wantListed(t, c, map[string]string{"/workspace/" + name: "file", "/workspace/etc-link": "link"})
	wantDownload(t, c, name, content)

	for method, paths := range map[string][]string{
		nethttp.MethodGet: {"/workspace/etc-link"},
		"download":        {"/workspace/etc-link/passwd", "/workspace/etc-link"},
		nethttp.MethodPut: {"/workspace/etc-link/new"},
	} {
		for _, path := range paths {
			status, answer, _ := c.call(t, method, path, nil)
			if status != nethttp.StatusConflict || bytes.Contains(answer, []byte(secret)) {
				t.Errorf("%s %s through the link: %d %q, want 409 and nothing of /etc", method, path, status, answer)
			}
		}
	}
}

// wantDownload checks that /workspace/name downloads as content, under its
// name.
func wantDownload(t *testing.T, c filesClient, name string, content []byte) {
	t.Helper()

	status, answer, header := c.call(t, "download", "/workspace/"+name, nil)
	_, params, err := mime.ParseMediaType(header.Get("Content-Disposition"))

	if status != nethttp.StatusOK || !bytes.Equal(answer, content) || err != nil || params["filename"] != name {
		t.Errorf("download: %d %q named %v, want 200 and the uploaded bytes named %q", status, answer, params, name)
	}
}

// wantListed checks that the listing of /workspace holds each entry of
// kinds with its kind.
func wantListed(t *testing.T, c filesClient, kinds map[string]string) {
	t.Helper()

	status, answer, _ := c.call(t, nethttp.MethodGet, "/workspace", nil)
	listed := map[string]string{}

	for _, e := range decodeAnswer[fileEntriesBody](t, answer).Entries {
		listed[e.Path] = e.Kind
	}

	for path, kind := range kinds {
		if status != nethttp.StatusOK || listed[path] != kind {
			t.Errorf("listing: %d %s, want %s as a %s", status, answer, path, kind)
		}
	}
}

// filesClient calls the Files routes as the holder of token.
type filesClient struct {
	base, token string
}

// call calls a Files route on path: GET lists, download reads a file's
// content, PUT uploads body. It returns the status, the answer and its
// header.
func (c filesClient) call(t *testing.T, method, path string, body []byte) (int, []byte, nethttp.Header) {
	t.Helper()

	route := "/v1/computer/files"
	if method != nethttp.MethodGet {
		route += "/content"
	}

	if method == "download" {
		method = nethttp.MethodGet
	}

	req, err := nethttp.NewRequestWithContext(t.Context(), method, c.base+route+"?path="+url.QueryEscape(path), bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/octet-stream")

	resp, err := nethttp.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}

	return resp.StatusCode, answer, resp.Header
}
