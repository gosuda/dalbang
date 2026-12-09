package http_test

import (
	"bytes"
	"crypto/rand"
	"io"
	"mime"
	nethttp "net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// fileRequest is a request of f's caller to a Files route.
func (f *fakeApp) fileRequest(t *testing.T, method, target string, body io.Reader) *nethttp.Request {
	t.Helper()

	r := httptest.NewRequestWithContext(t.Context(), method, target, body)
	r.Header.Set("Authorization", "Bearer "+f.accessToken)

	return r
}

// TestNew_listFilesRoute: a listing hands its use case the directory the
// query names and answers with the entries, their times in UTC.
func TestNew_listFilesRoute(t *testing.T) {
	t.Parallel()

	f := newFakeApp()

	rec, body := serve(t, newHandler(t, f), f.fileRequest(t, "GET", "/v1/computer/files?path=%2Fworkspace", nil))
	want := map[string]any{"entries": []any{
		map[string]any{"path": "/workspace/report.md", "kind": "file", "size": float64(2048), "mod_time": "2026-12-08T09:30:00Z"},
		map[string]any{"path": "/workspace/site", "kind": "dir", "size": float64(4096), "mod_time": "2026-12-08T09:31:00Z"},
	}}

	if calls, _ := f.fakeFiles.recorded(); rec.Code != 200 || !reflect.DeepEqual(body, want) || !reflect.DeepEqual(calls, []any{listFilesCall{f.principal, "/workspace"}}) {
		t.Errorf("listing: %d %v after calls %+v, want 200 and the entries of /workspace", rec.Code, body, calls)
	}
}

// TestNew_downloadFileRoute: a download answers with the file's bytes and
// headers that make a browser save them under the file's name, whatever
// characters it holds, and closes the reader.
func TestNew_downloadFileRoute(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	name := "보고서 \"final\"\r\n.pdf"

	rec := httptest.NewRecorder()
	newHandler(t, f).ServeHTTP(rec, f.fileRequest(t, "GET", "/v1/computer/files/content?path="+url.QueryEscape("/workspace/"+name), nil))

	header := rec.Header()
	want := nethttp.Header{
		"Content-Type":           {"application/octet-stream"},
		"Content-Length":         {strconv.Itoa(len(f.content))},
		"X-Content-Type-Options": {"nosniff"},
		"Cache-Control":          {"no-store"},
	}

	for key := range want {
		if header.Get(key) != want.Get(key) {
			t.Errorf("header %s = %q, want %q", key, header.Get(key), want.Get(key))
		}
	}

	wantAttachment(t, header, name)

	calls, closed := f.fakeFiles.recorded()
	if rec.Code != 200 || rec.Body.String() != string(f.content) || closed != 1 || !reflect.DeepEqual(calls, []any{openFileCall{f.principal, port.GuestPath("/workspace/" + name)}}) {
		t.Errorf("download: %d %q, %d closes after calls %+v; want 200, the bytes and the reader closed", rec.Code, rec.Body, closed, calls)
	}
}

// wantAttachment checks that header makes a browser save the answer as
// name.
func wantAttachment(t *testing.T, header nethttp.Header, name string) {
	t.Helper()

	disposition, params, err := mime.ParseMediaType(header.Get("Content-Disposition"))
	if err != nil || disposition != "attachment" || params["filename"] != name {
		t.Errorf("Content-Disposition %q reads as %q %v, %v; want an attachment named %q", header.Get("Content-Disposition"), disposition, params, err, name)
	}
}

// TestNew_uploadFileRoute: an upload hands its use case the body's bytes
// for the path the query names, and answers with the new file's entry.
func TestNew_uploadFileRoute(t *testing.T) {
	t.Parallel()

	f := newFakeApp()
	r := f.fileRequest(t, "PUT", "/v1/computer/files/content?path=%2Fworkspace%2Fnew.bin", strings.NewReader("uploaded bytes"))
	r.Header.Set("Content-Type", "application/octet-stream")

	rec, body := serve(t, newHandler(t, f), r)

	calls, _ := f.fakeFiles.recorded()
	if rec.Code != 200 || body["path"] != "/workspace/new.bin" || body["size"] != float64(len("uploaded bytes")) ||
		!reflect.DeepEqual(calls, []any{uploadFileCall{f.principal, "/workspace/new.bin", "uploaded bytes"}}) {
		t.Errorf("upload: %d %v after calls %+v, want 200 and the new file's entry", rec.Code, body, calls)
	}
}

// TestNew_fileRoutesRefuse: what a Files route refuses before its use case
// runs, and a use case's failure, answer with the error contract, never
// with file bytes; a refusal before the use case reads no byte of the body.
func TestNew_fileRoutesRefuse(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name, method, target, contentType string
		length                            int64
		failure                           error
		want                              errorAnswer
	}{
		{name: "no path", method: "GET", target: "/v1/computer/files", want: errorAnswer{400, "path"}},
		{name: "two paths", method: "GET", target: "/v1/computer/files/content?path=%2Fa&path=%2Fb", want: errorAnswer{400, "path"}},
		{name: "upload not as bytes", method: "PUT", target: "/v1/computer/files/content?path=%2Fworkspace%2Fa", contentType: "application/json", want: errorAnswer{400, "content_type"}},
		{name: "upload declared over the cap", method: "PUT", target: "/v1/computer/files/content?path=%2Fworkspace%2Fa", contentType: "application/octet-stream", length: port.MaxUploadBytes + 1, want: errorAnswer{400, "body"}},
		{name: "download of a directory", method: "GET", target: "/v1/computer/files/content?path=%2Fworkspace", failure: port.ErrConflict, want: errorAnswer{409, ""}},
		{name: "listing on a stopped computer", method: "GET", target: "/v1/computer/files?path=%2Fworkspace", failure: port.ErrConflict, want: errorAnswer{409, ""}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeApp()
			f.fakeFiles.err = tc.failure

			read := &countingReader{}
			r := f.fileRequest(t, tc.method, tc.target, read)
			r.ContentLength = tc.length
			r.Header.Set("Content-Type", tc.contentType)

			rec, body := serve(t, newHandler(t, f), r)
			tc.want.check(t, rec, body)

			if calls, _ := f.fakeFiles.recorded(); tc.failure == nil && (len(calls) > 0 || read.n > 0) {
				t.Errorf("calls %v and %d body reads, want none before the use case", calls, read.n)
			}
		})
	}
}

// errorAnswer is an answer of the JSON error contract: its status and,
// unless empty, its field.
type errorAnswer struct {
	status int
	field  string
}

func (want errorAnswer) check(t *testing.T, rec *httptest.ResponseRecorder, body map[string]any) {
	t.Helper()

	if rec.Code != want.status || rec.Header().Get("Content-Type") != "application/json" || body["request_id"] == "" {
		t.Errorf("%d %s %v, want %d with the JSON error contract", rec.Code, rec.Header().Get("Content-Type"), body, want.status)
	}

	if want.field != "" && body["field"] != want.field {
		t.Errorf("field %v, want %s", body["field"], want.field)
	}
}

// countingReader counts the reads of a body that a route should not read.
type countingReader struct{ n int }

func (c *countingReader) Read([]byte) (int, error) {
	c.n++

	return 0, io.EOF
}

// TestNew_fileTransfersOutlastTheServerTimeouts: an upload sent and a
// download read slowly, but steadily, take longer than the server's 30 s
// read and write timeouts and still finish; an upload that stalls fails.
func TestNew_fileTransfersOutlastTheServerTimeouts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeApp()
		f.fakeFiles.content = bytes.Repeat([]byte("z"), 512<<10)

		client, stop := serveOnPipes(newHandler(t, f))
		defer stop()

		var senders sync.WaitGroup
		defer senders.Wait()

		chunk := []byte(rand.Text())
		slow, sw := io.Pipe()

		// Nine chunks 10 s apart: 90 s in all.
		senders.Go(func() {
			for range 9 {
				time.Sleep(10 * time.Second)
				_, _ = sw.Write(chunk)
			}
			_ = sw.Close()
		})

		if status := upload(t, client, f, slow); status != 200 {
			t.Errorf("a slow upload answered %d, want 200", status)
		}

		if got := slowDownload(t, client, f); got != len(f.fakeFiles.content) {
			t.Errorf("a slow download read %d bytes, want %d", got, len(f.fakeFiles.content))
		}

		// The client gives up long after the server's 30 s.
		stalled, stalledW := io.Pipe()

		senders.Go(func() {
			_, _ = stalledW.Write(chunk)
			time.Sleep(5 * time.Minute)
			_ = stalledW.Close()
		})

		if status := upload(t, client, f, stalled); status == 200 {
			t.Error("an upload that stalled succeeded")
		}
	})
}

// TestNew_uploadCloseEndsAStalledRead: a use case that closes an upload's
// body ends a read of it that waits on a stalled client at once, not when
// the transfer's idle deadline passes.
func TestNew_uploadCloseEndsAStalledRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeApp()
		f.fakeFiles.stop = true

		client, stop := serveOnPipes(newHandler(t, f))
		defer stop()

		var sender sync.WaitGroup
		defer sender.Wait()

		stalled, w := io.Pipe()

		sender.Go(func() {
			_, _ = w.Write([]byte(rand.Text()))
			time.Sleep(5 * time.Minute)
			_ = w.Close()
		})

		if status := upload(t, client, f, stalled); status == 200 {
			t.Error("an upload whose body closed early succeeded")
		}

		f.fakeFiles.mu.Lock()
		took := f.fakeFiles.readAfterClose
		f.fakeFiles.mu.Unlock()

		if took != 0 {
			t.Errorf("the read after Close ended %v later, want at once", took)
		}
	})
}

// upload sends body to the upload route and returns the status, 0 when
// the request failed.
func upload(t *testing.T, client *nethttp.Client, f *fakeApp, body io.Reader) int {
	t.Helper()

	r, err := nethttp.NewRequestWithContext(t.Context(), "PUT", "http://dalbang/v1/computer/files/content?path=%2Fworkspace%2Fslow", body)
	if err != nil {
		t.Fatal(err)
	}

	r.Header.Set("Content-Type", "application/octet-stream")
	r.Header.Set("Authorization", "Bearer "+f.accessToken)

	res, err := client.Do(r)
	if err != nil {
		return 0
	}

	_ = res.Body.Close()

	return res.StatusCode
}

// slowDownload reads a file 64 KiB every 10 s and returns how much it read.
func slowDownload(t *testing.T, client *nethttp.Client, f *fakeApp) int {
	t.Helper()

	r, err := nethttp.NewRequestWithContext(t.Context(), "GET", "http://dalbang/v1/computer/files/content?path=%2Fworkspace%2Fbig", nil)
	if err != nil {
		t.Fatal(err)
	}

	r.Header.Set("Authorization", "Bearer "+f.accessToken)

	res, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()

	var got bytes.Buffer

	for {
		time.Sleep(10 * time.Second)

		if _, err := io.CopyN(&got, res.Body, 64<<10); err != nil {
			return got.Len()
		}
	}
}
