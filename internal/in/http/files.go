package http

import (
	"errors"
	"io"
	"mime"
	nethttp "net/http"
	"path"
	"strconv"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

const (
	// transferIdle is how long a file transfer may stall: each read of an
	// upload and each write of a download, of at most transferChunk bytes,
	// moves the connection's deadlines this far ahead, past the server's
	// fixed read and write timeouts, so a slow but steady transfer finishes
	// and a stalled one fails.
	transferIdle  = 30 * time.Second
	transferChunk = 32 << 10
)

type (
	fileEntryBody struct {
		Path    port.GuestPath `json:"path"`
		Kind    port.FileKind  `json:"kind"`
		Size    int64          `json:"size"`
		ModTime time.Time      `json:"mod_time"`
	}

	fileEntriesBody struct {
		Entries []fileEntryBody `json:"entries"`
	}
)

func (h *handler) fileRoutes() []route {
	return []route{
		{nethttp.MethodGet, "/v1/computer/files", h.authenticated(h.listFiles)},
		{nethttp.MethodGet, "/v1/computer/files/content", h.authenticated(h.downloadFile)},
		{nethttp.MethodPut, "/v1/computer/files/content", h.authenticated(h.uploadFile)},
	}
}

func (h *handler) listFiles(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	dir, err := pathParam(r)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	entries, err := h.app.ListFiles(r.Context(), p, dir)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	body := fileEntriesBody{Entries: make([]fileEntryBody, len(entries))}
	for i, e := range entries {
		body.Entries[i] = fileEntryBody(e)
	}

	writeJSON(w, nethttp.StatusOK, body)
}

func (h *handler) downloadFile(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	file, err := pathParam(r)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	entry, content, err := h.app.OpenFile(r.Context(), p, file)
	if err != nil {
		h.writeError(w, r, err)

		return
	}
	defer content.Close()

	header := w.Header()
	header.Set("Content-Type", "application/octet-stream")
	header.Set("Content-Length", strconv.FormatInt(entry.Size, 10))
	header.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(string(entry.Path))}))
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(nethttp.StatusOK)

	// A file that shrinks while it is read ends the copy short, and the
	// server then closes the connection, so the client sees the cut.
	_, _ = io.Copy(movingWriter{w: w, rc: nethttp.NewResponseController(w)}, content)
}

func (h *handler) uploadFile(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	file, err := pathParam(r)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/octet-stream" {
		h.writeError(w, r, &port.InvalidError{Field: "content_type", Reason: "must be application/octet-stream"})

		return
	}

	// A declared length over the cap is refused before a byte is read.
	if r.ContentLength > port.MaxUploadBytes {
		h.writeError(w, r, port.ErrUploadTooLarge)

		return
	}

	entry, err := h.app.UploadFile(r.Context(), p, file, &movingReader{r: r.Body, rc: nethttp.NewResponseController(w)})
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	writeJSON(w, nethttp.StatusOK, fileEntryBody(entry))
}

// pathParam reads the one path query parameter as a guest path, which the
// use case checks.
func pathParam(r *nethttp.Request) (port.GuestPath, error) {
	values := r.URL.Query()["path"]
	if len(values) != 1 {
		return "", &port.InvalidError{Field: "path", Reason: "must be given once"}
	}

	return port.GuestPath(values[0]), nil
}

// moveDeadlines moves the connection's read and write deadlines to
// transferIdle from now. A connection that cannot move them, such as a
// test's recorder, has none to move.
func moveDeadlines(rc *nethttp.ResponseController) {
	at := time.Now().Add(transferIdle)
	_ = rc.SetReadDeadline(at)
	_ = rc.SetWriteDeadline(at)
}

// movingReader is an upload's body. Its Close ends a read under way by
// moving the read deadline to now, which a Close of the body cannot: the
// body's Close waits for its Read. A body that has ended keeps its
// deadline, so the server's own read after it is left alone.
type movingReader struct {
	r io.Reader

	mu sync.Mutex
	// +checklocks:mu
	rc *nethttp.ResponseController
	// closed and ended under mu order a Read's move of the deadline before
	// a Close's, so no Read moves it past a Close.
	// +checklocks:mu
	closed bool
	// +checklocks:mu
	ended bool
}

// errUploadClosed fails a read of an upload's body after Close.
var errUploadClosed = errors.New("the upload's body was closed")

func (m *movingReader) Read(p []byte) (int, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()

		return 0, errUploadClosed
	}
	moveDeadlines(m.rc)
	m.mu.Unlock()

	n, err := m.r.Read(p[:min(len(p), transferChunk)])
	if err != nil {
		m.mu.Lock()
		m.ended = true
		m.mu.Unlock()
	}

	return n, err
}

func (m *movingReader) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.closed = true
	if m.ended {
		return nil
	}

	return m.rc.SetReadDeadline(time.Now())
}

type movingWriter struct {
	w  io.Writer
	rc *nethttp.ResponseController
}

func (m movingWriter) Write(p []byte) (int, error) {
	var written int

	for written < len(p) {
		moveDeadlines(m.rc)

		n, err := m.w.Write(p[written:min(len(p), written+transferChunk)])
		written += n

		if err != nil {
			return written, err
		}
	}

	return written, nil
}
