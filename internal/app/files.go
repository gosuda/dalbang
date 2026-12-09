package app

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gosuda.org/dalbang/internal/port"
)

// guestFiles is the guest program of Files: it reaches a path's file
// without following a link at any of its names, and says how it went by its
// exit status.
//
//go:embed guestfiles.py
var guestFiles string

// The exit statuses of guestFiles.
const (
	filesMissing   = 3
	filesWrongKind = 4
	filesCutShort  = 5
	filesDenied    = 6
)

const (
	// guestPython is the image's Python. -I keeps the desktop user's
	// environment and site packages out of it, so nothing a bot can write
	// runs inside the walk.
	guestPython = "/usr/bin/python3"
	// frameBytes bounds one frame of an upload.
	frameBytes = 64 << 10
	// maxListing bounds what a listing may print, some 100,000 entries, so
	// a directory a bot filled cannot fill the server's memory.
	maxListing = 16 << 20
	// stderrBytes is how much of guestFiles' error output an error keeps.
	stderrBytes = 4 << 10
	// cutShortWait bounds how long a computer leaving Ready waits for an
	// upload it ended short to remove what it wrote, which takes a guest
	// that is not stuck a moment.
	cutShortWait = 5 * time.Second
)

func (c *computers) ListFiles(ctx context.Context, p port.Principal, dir port.GuestPath) ([]port.FileEntry, error) {
	if err := dir.Validate(); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, fileTimeout)
	defer cancel()

	ctx, use, err := c.useGuest(ctx, p.Account.ID, nil)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", dir, err)
	}
	defer use.end()

	out := &limitedBuffer{limit: maxListing}

	if err := use.run(ctx, port.ExecSpec{Argv: filesArgv("list", dir), Stdout: out}, port.ErrNotFound, nil); err != nil {
		return nil, fmt.Errorf("list %s: %w", dir, err)
	}

	if out.over {
		return nil, fmt.Errorf("list %s: the listing is over %d bytes", dir, maxListing)
	}

	entries, err := parseListing(dir, out.Bytes())
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", dir, err)
	}

	return entries, nil
}

func (c *computers) OpenFile(ctx context.Context, p port.Principal, file port.GuestPath) (port.FileEntry, io.ReadCloser, error) {
	if err := file.Validate(); err != nil {
		return port.FileEntry{}, nil, err
	}

	ctx, use, err := c.useGuest(ctx, p.Account.ID, nil)
	if err != nil {
		return port.FileEntry{}, nil, fmt.Errorf("open %s: %w", file, err)
	}

	// The pipe closes with the command's context, so a command killed
	// while nobody reads its output is not left writing to it.
	pr, pw := io.Pipe()
	stopPipe := context.AfterFunc(ctx, func() { _ = pr.CloseWithError(context.Cause(ctx)) })

	var read sync.WaitGroup

	read.Go(func() {
		defer use.end()

		err := use.run(ctx, port.ExecSpec{Argv: filesArgv("read", file), Stdout: pw}, port.ErrNotFound, nil)
		stopPipe()
		pw.CloseWithError(err)
	})

	closeFile := func() {
		use.cancel(errFileClosed)
		read.Wait()
	}

	content := bufio.NewReader(pr)

	entry, err := readEntry(content, file)
	if err != nil {
		closeFile()

		return port.FileEntry{}, nil, fmt.Errorf("open %s: %w", file, err)
	}

	return entry, &fileReader{r: content, left: entry.Size, close: closeFile}, nil
}

func (c *computers) UploadFile(ctx context.Context, p port.Principal, file port.GuestPath, r io.ReadCloser) (port.FileEntry, error) {
	if err := file.Validate(); err != nil {
		return port.FileEntry{}, err
	}

	in := &frames{r: r, left: port.MaxUploadBytes}

	// A client that goes away ends r, which ends the frames short, and
	// guestFiles then removes what it wrote, which a kill would leave.
	ctx, use, err := c.useGuest(context.WithoutCancel(ctx), p.Account.ID, in)
	if err != nil {
		return port.FileEntry{}, fmt.Errorf("upload %s: %w", file, err)
	}
	defer use.end()

	out := &limitedBuffer{limit: stderrBytes}

	err = use.run(ctx, port.ExecSpec{Argv: filesArgv("write", file), Stdin: in, Stdout: out}, port.ErrConflict, in)

	switch {
	case in.err != nil:
		return port.FileEntry{}, fmt.Errorf("upload %s: %w", file, in.err)
	case err != nil:
		return port.FileEntry{}, fmt.Errorf("upload %s: %w", file, err)
	}

	entry, err := readEntry(bufio.NewReader(&out.Buffer), file)
	if err != nil {
		return port.FileEntry{}, fmt.Errorf("upload %s: %w", file, err)
	}

	return entry, nil
}

// errFileClosed ends the read of a file whose reader was closed.
var errFileClosed = errors.New("the file was closed")

// filesArgv runs guestFiles' op on path, whose names it walks from the
// guest's root directory.
func filesArgv(op string, path port.GuestPath) []string {
	return append([]string{guestPython, "-I", "-c", guestFiles, op}, strings.Split(string(path)[1:], "/")...)
}

// guestUse is one use of a Ready computer by a guest command outside a
// task's tools, as Files and MCP servers make: it keeps the computer from
// idling out, and leaving Ready waits for it.
type guestUse struct {
	m         *machine
	r         *running
	cancel    context.CancelCauseFunc
	stopLeave func() bool
}

// useGuest starts a use of owner's computer, which must be Ready, and returns
// the context of the use: ctx, which ends with errNotReady once the
// computer leaves Ready. For an upload, whose command a kill would stop
// with part of the file left in the user's folder, leaving Ready first ends
// upload short with errNotReady, which has guestFiles remove what it
// wrote, and ends ctx only if the command has not ended cutShortWait later.
func (c *computers) useGuest(ctx context.Context, owner port.AccountID, upload *frames) (context.Context, *guestUse, error) {
	if err := c.backend(); err != nil {
		return nil, nil, err
	}

	m := c.machine(owner)

	m.mu.Lock()
	r := m.run
	if r != nil {
		r.uses.Add(1)
		m.guestUses++
		m.touch()
	}
	m.mu.Unlock()

	if r == nil {
		return nil, nil, errNotReady
	}

	ctx, cancel := context.WithCancelCause(ctx)

	leave := func() { cancel(errNotReady) }
	if upload != nil {
		leave = func() {
			upload.stop(errNotReady)

			kill := time.AfterFunc(cutShortWait, func() { cancel(errNotReady) })
			context.AfterFunc(ctx, func() { kill.Stop() })
		}
	}

	return ctx, &guestUse{m: m, r: r, cancel: cancel, stopLeave: r.onLeave(leave)}, nil
}

// end ends the use once its command has returned.
func (u *guestUse) end() {
	u.stopLeave()
	u.cancel(nil)

	u.m.mu.Lock()
	u.m.guestUses--
	u.m.touch()
	u.m.mu.Unlock()

	u.r.uses.Done()
}

// run runs spec, a guestFiles command, as the desktop user in the guest's
// root directory. It fails with the cause of ctx, the use's, when that
// ends, which kills the command; with missing when a name of the path is missing;
// with ErrConflict when one is of the wrong kind or a link; and with
// ErrForbidden when the desktop user may not read or write there. cut, when
// the command reads frames, explains a status of filesCutShort.
func (u *guestUse) run(ctx context.Context, spec port.ExecSpec, missing error, cut *frames) error {
	stderr := &limitedBuffer{limit: stderrBytes}
	spec.WorkDir, spec.Stderr = "/", stderr

	status, err := u.r.comp.Exec(ctx, spec)

	switch {
	case err != nil:
		return err
	case status == 0:
		return nil
	case status == filesMissing:
		return missing
	case status == filesWrongKind:
		return fmt.Errorf("a name of the path is not of the kind the use needs, or is a link: %w", port.ErrConflict)
	case status == filesDenied:
		return fmt.Errorf("the desktop user may not reach the path: %w", port.ErrForbidden)
	case status == filesCutShort && cut != nil && cut.err != nil:
		return cut.err
	default:
		return fmt.Errorf("the guest's file command exited with status %d: %q", status, stderr.String())
	}
}

// readEntry reads guestFiles' line about file: its size, mtime and names.
func readEntry(r *bufio.Reader, file port.GuestPath) (port.FileEntry, error) {
	line, err := r.ReadString('\n')
	if errors.Is(err, io.EOF) {
		return port.FileEntry{}, errors.New("the guest's file command printed no entry")
	}

	if err != nil {
		return port.FileEntry{}, err
	}

	e, err := parseEntryLine(line)
	if err != nil {
		return port.FileEntry{}, err
	}

	return port.FileEntry{Path: file, Kind: port.FileRegular, Size: e.size, ModTime: time.Unix(0, e.mtime).UTC()}, nil
}

// entryLine is guestFiles' line about a file it read or wrote.
type entryLine struct {
	size, mtime int64
	// links is how many names the file has: more than one when a hard link
	// names it besides the path.
	links int64
}

func parseEntryLine(line string) (entryLine, error) {
	fields := strings.Fields(line)
	if len(fields) != 3 {
		return entryLine{}, fmt.Errorf("the guest's file command printed the entry %q", line)
	}

	size, sizeErr := strconv.ParseInt(fields[0], 10, 64)
	mtime, mtimeErr := strconv.ParseInt(fields[1], 10, 64)
	links, linksErr := strconv.ParseInt(fields[2], 10, 64)

	if err := errors.Join(sizeErr, mtimeErr, linksErr); err != nil || size < 0 || links < 1 {
		return entryLine{}, fmt.Errorf("the guest's file command printed the entry %q: %w", line, err)
	}

	return entryLine{size: size, mtime: mtime, links: links}, nil
}

// listingFields is how many NUL-terminated fields guestFiles prints for one
// entry: name, kind, size and mtime.
const listingFields = 4

// parseListing reads guestFiles' listing of dir, sorted by name. It leaves
// out an entry whose name is not UTF-8, which no GuestPath names.
func parseListing(dir port.GuestPath, out []byte) ([]port.FileEntry, error) {
	fields := bytes.Split(out, []byte{0})
	if len(fields)%listingFields != 1 || len(fields[len(fields)-1]) != 0 {
		return nil, fmt.Errorf("the guest's listing is cut: %d fields", len(fields)-1)
	}

	entries := make([]port.FileEntry, 0, len(fields)/listingFields)

	for e := range slices.Chunk(fields[:len(fields)-1], listingFields) {
		name, kind := string(e[0]), port.FileKind(e[1])
		size, sizeErr := strconv.ParseInt(string(e[2]), 10, 64)
		mtime, mtimeErr := strconv.ParseInt(string(e[3]), 10, 64)

		if err := errors.Join(sizeErr, mtimeErr); err != nil || !knownKind(kind) {
			return nil, fmt.Errorf("the guest's listing holds the entry %q: %w", e, err)
		}

		if !utf8.ValidString(name) {
			continue
		}

		entries = append(entries, port.FileEntry{
			Path:    port.GuestPath(string(dir) + "/" + name),
			Kind:    kind,
			Size:    size,
			ModTime: time.Unix(0, mtime).UTC(),
		})
	}

	slices.SortFunc(entries, func(a, b port.FileEntry) int { return strings.Compare(string(a.Path), string(b.Path)) })

	return entries, nil
}

func knownKind(k port.FileKind) bool {
	switch k {
	case port.FileRegular, port.FileDir, port.FileLink, port.FileOther:
		return true
	default:
		return false
	}
}

// fileReader gives exactly left bytes of r, or fewer and then
// io.ErrUnexpectedEOF.
type fileReader struct {
	r     io.Reader
	left  int64
	close func()
}

func (f *fileReader) Read(p []byte) (int, error) {
	if f.left == 0 {
		return 0, io.EOF
	}

	n, err := f.r.Read(p[:min(int64(len(p)), f.left)])
	f.left -= int64(n)

	if errors.Is(err, io.EOF) && f.left > 0 {
		return n, io.ErrUnexpectedEOF
	}

	return n, err
}

// Close ends the guest's read, if it still runs, and waits for its end.
func (f *fileReader) Close() error {
	f.close()

	return nil
}

// frames is r as guestFiles reads an upload: frames of r's bytes, each a
// line with its length in decimal and then that many bytes, and a frame of
// length 0 once r ends. More than left bytes, or a read of r that fails,
// ends the frames without the last, so guestFiles writes nothing; err says
// why. Closing the frames closes r; stop closes it too, and ends the
// frames without the last for cause.
type frames struct {
	r     io.ReadCloser
	left  int64
	chunk [frameBytes]byte
	buf   []byte
	frame []byte // what is still to give of the current frame, in buf
	ended bool
	err   error

	mu sync.Mutex
	// +checklocks:mu
	cause error
}

func (f *frames) Read(p []byte) (int, error) {
	for len(f.frame) == 0 {
		if f.ended {
			return 0, io.EOF
		}

		f.next()
	}

	n := copy(p, f.frame)
	f.frame = f.frame[n:]

	return n, nil
}

func (f *frames) Close() error { return f.r.Close() }

// stop ends the frames short for cause, from any goroutine: the read of r
// under way, if any, ends, and no frame that comes after it.
func (f *frames) stop(cause error) {
	f.mu.Lock()
	f.cause = cause
	f.mu.Unlock()

	_ = f.r.Close()
}

func (f *frames) stopped() error {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.cause
}

// next reads the next frame from r.
func (f *frames) next() {
	n, err := f.r.Read(f.chunk[:])
	if cause := f.stopped(); cause != nil {
		f.ended, f.err = true, cause

		return
	}

	f.left -= int64(n)
	if f.left < 0 {
		f.ended, f.err = true, port.ErrUploadTooLarge

		return
	}

	f.buf = f.buf[:0]
	if n > 0 {
		f.buf = append(strconv.AppendInt(f.buf, int64(n), 10), '\n')
		f.buf = append(f.buf, f.chunk[:n]...)
	}

	switch {
	case errors.Is(err, io.EOF):
		f.buf = append(f.buf, "0\n"...)
		f.ended = true
	case err != nil:
		f.ended, f.err = true, fmt.Errorf("read the upload: %w", err)
	}

	f.frame = f.buf
}

// limitedBuffer keeps the first limit bytes written to it and notes that
// more came.
type limitedBuffer struct {
	bytes.Buffer
	limit int
	over  bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	keep := min(len(p), b.limit-b.Len())
	b.Buffer.Write(p[:keep])
	b.over = b.over || keep < len(p)

	return len(p), nil
}
