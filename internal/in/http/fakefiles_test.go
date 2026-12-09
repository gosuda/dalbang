package http_test

import (
	"bytes"
	"context"
	"io"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// fakeFiles is a port.Files whose answers each test sets: entries for
// every listing, content as every file's bytes. Each use case records its
// call, an upload with the bytes it read.
type fakeFiles struct {
	entries []port.FileEntry
	content []byte
	// err fails every use case.
	err error
	// stop makes an upload close the body after its first read, as the
	// app does to stop reading it early, and then read on.
	stop bool

	mu sync.Mutex
	// +checklocks:mu
	calls []any
	// +checklocks:mu
	closed int
	// readAfterClose is how long, for stop, the read after Close took.
	// +checklocks:mu
	readAfterClose time.Duration
}

type (
	listFilesCall struct {
		p   port.Principal
		dir port.GuestPath
	}
	openFileCall struct {
		p    port.Principal
		file port.GuestPath
	}
	uploadFileCall struct {
		p    port.Principal
		file port.GuestPath
		data string
	}
)

func newFakeFiles() *fakeFiles {
	return &fakeFiles{
		entries: []port.FileEntry{
			{Path: "/workspace/report.md", Kind: port.FileRegular, Size: 2048, ModTime: time.Date(2026, 12, 8, 18, 30, 0, 0, seoul)},
			{Path: "/workspace/site", Kind: port.FileDir, Size: 4096, ModTime: time.Date(2026, 12, 8, 18, 31, 0, 0, seoul)},
		},
		content: []byte("the file's bytes"),
	}
}

func (f *fakeFiles) record(call any) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, call)
}

func (f *fakeFiles) recorded() ([]any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]any(nil), f.calls...), f.closed
}

func (f *fakeFiles) ListFiles(_ context.Context, p port.Principal, dir port.GuestPath) ([]port.FileEntry, error) {
	f.record(listFilesCall{p, dir})

	return f.entries, f.err
}

func (f *fakeFiles) OpenFile(_ context.Context, p port.Principal, file port.GuestPath) (port.FileEntry, io.ReadCloser, error) {
	f.record(openFileCall{p, file})

	if f.err != nil {
		return port.FileEntry{}, nil, f.err
	}

	entry := port.FileEntry{Path: file, Kind: port.FileRegular, Size: int64(len(f.content)), ModTime: f.entries[0].ModTime}

	return entry, &fakeContent{Reader: bytes.NewReader(f.content), f: f}, nil
}

func (f *fakeFiles) UploadFile(_ context.Context, p port.Principal, file port.GuestPath, r io.ReadCloser) (port.FileEntry, error) {
	data, err := f.read(r)
	f.record(uploadFileCall{p, file, string(data)})

	if err != nil {
		return port.FileEntry{}, err
	}

	return port.FileEntry{Path: file, Kind: port.FileRegular, Size: int64(len(data)), ModTime: f.entries[0].ModTime}, f.err
}

// read reads all of an upload's body r, or, for stop, its first read, then
// closes r while a second read waits on the client.
func (f *fakeFiles) read(r io.ReadCloser) ([]byte, error) {
	if !f.stop {
		return io.ReadAll(r)
	}

	first := make([]byte, 64<<10)
	n, _ := r.Read(first)

	var (
		second sync.WaitGroup
		err    error
		closed time.Time
	)

	second.Go(func() { _, err = r.Read(make([]byte, 1)) })
	time.Sleep(time.Second)

	_ = r.Close()
	closed = time.Now()
	second.Wait()

	f.mu.Lock()
	f.readAfterClose = time.Since(closed)
	f.mu.Unlock()

	return first[:n], err
}

type fakeContent struct {
	*bytes.Reader
	f *fakeFiles
}

func (c *fakeContent) Close() error {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()

	c.f.closed++

	return nil
}
