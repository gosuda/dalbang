// Package web serves the Flutter web client that the binary embeds, from
// the same origin as the API: its files with their content types, a cache
// policy that keeps hashed assets for good and revalidates everything else,
// index.html for the client's own routes, and the security headers the
// client runs under.
package web

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	nethttp "net/http"
	"path"
	"strings"
	"time"
)

// dist holds the client: web/ is the Flutter build that scripts/build-web.sh
// copies in, and not-built/ the page a binary built without it serves.
//
//go:embed all:dist
var dist embed.FS

// policy is the Content-Security-Policy of every file. The Flutter build
// runs its CanvasKit renderer as WebAssembly, which needs
// 'wasm-unsafe-eval', and the engine writes inline style elements, which
// need 'unsafe-inline' for styles. Headless Chrome confirms both: without
// either, it reports the violation, and without the first the client never
// starts. Text in a script that the bundled fonts lack makes the engine
// fetch a fallback font from fonts.gstatic.com. The WebSockets and the API
// are same origin, which 'self' covers.
const policy = "default-src 'self'; " +
	"script-src 'self' 'wasm-unsafe-eval'; " +
	"style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data: blob:; " +
	"font-src 'self' https://fonts.gstatic.com; " +
	"connect-src 'self' https://fonts.gstatic.com; " +
	"object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"

const (
	cacheForever    = "public, max-age=31536000, immutable"
	cacheRevalidate = "no-cache"
)

// A file's answer may take writeFloor plus the time its bytes take at
// slowestReader, 256 kbit/s, a weak mobile link. The server's fixed write
// timeout would cut CanvasKit's 7 MB off a link below 2 Mbit/s, and a cut
// wasm or main.dart.js leaves the page blank. The bound still frees the
// connection of a reader slower than that.
const (
	writeFloor    = 30 * time.Second
	slowestReader = 32 << 10 // bytes a second
)

// contentTypes names the type of each extension the build holds, so the
// answer never depends on the host's MIME tables. Any other file is
// application/octet-stream, which nosniff keeps from being read as a script.
var contentTypes = map[string]string{
	".html":  "text/html; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".mjs":   "text/javascript; charset=utf-8",
	".json":  "application/json",
	".map":   "application/json",
	".wasm":  "application/wasm",
	".png":   "image/png",
	".ico":   "image/vnd.microsoft.icon",
	".svg":   "image/svg+xml",
	".otf":   "font/otf",
	".ttf":   "font/ttf",
	".woff2": "font/woff2",
}

type file struct {
	contentType, cacheControl, etag string
	size                            int64
}

type site struct {
	files fs.FS
	index map[string]file
}

// Handler serves the embedded client: the Flutter build when the binary was
// built after scripts/build-web.sh, else the page that says how to build it.
func Handler() (nethttp.Handler, error) {
	root := "dist/web"
	if _, err := fs.Stat(dist, root+"/index.html"); errors.Is(err, fs.ErrNotExist) {
		root = "dist/not-built"
	}

	files, err := fs.Sub(dist, root)
	if err != nil {
		return nil, err
	}

	return New(files)
}

// New serves files, which must hold index.html. A file whose
// precache_manifest.json entry has urlHashed set carries its content hash in
// its name and is cached for good; every other file is revalidated by ETag.
// Names that start with a dot are build bookkeeping, not part of the site.
func New(files fs.FS) (nethttp.Handler, error) {
	hashed, err := hashedURLs(files)
	if err != nil {
		return nil, err
	}

	index := map[string]file{}

	err = fs.WalkDir(files, ".", func(name string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case name != "." && strings.HasPrefix(d.Name(), "."):
			if d.IsDir() {
				return fs.SkipDir
			}

			return nil
		case d.IsDir():
			return nil
		}

		etag, size, err := contentTag(files, name)
		if err != nil {
			return err
		}

		f := file{contentType: "application/octet-stream", cacheControl: cacheRevalidate, etag: etag, size: size}
		if t, ok := contentTypes[path.Ext(name)]; ok {
			f.contentType = t
		}

		if hashed[name] {
			f.cacheControl = cacheForever
		}

		index[name] = f

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("index the web client: %w", err)
	}

	if _, ok := index["index.html"]; !ok {
		return nil, errors.New("the web client has no index.html")
	}

	return &site{files: files, index: index}, nil
}

func hashedURLs(files fs.FS) (map[string]bool, error) {
	data, err := fs.ReadFile(files, "precache_manifest.json")

	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, err
	}

	var manifest struct {
		Entries []struct {
			URL       string `json:"url"`
			URLHashed bool   `json:"urlHashed"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("read precache_manifest.json: %w", err)
	}

	hashed := map[string]bool{}
	for _, e := range manifest.Entries {
		hashed[e.URL] = e.URLHashed
	}

	return hashed, nil
}

// contentTag returns the ETag of the file name and its size.
func contentTag(files fs.FS, name string) (string, int64, error) {
	f, err := files.Open(name)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()

	sum := sha256.New()

	size, err := io.Copy(sum, f)
	if err != nil {
		return "", 0, err
	}

	return `"` + hex.EncodeToString(sum.Sum(nil)[:16]) + `"`, size, nil
}

// ServeHTTP answers a path the client has with that file and an
// extensionless path, one of the client's own routes, with index.html. A
// missing path with an extension names a file the build lacks and is 404.
func (s *site) ServeHTTP(w nethttp.ResponseWriter, r *nethttp.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", policy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")

	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "" {
		name = "index.html"
	}

	f, ok := s.index[name]
	if !ok && path.Ext(name) == "" {
		name, f, ok = "index.html", s.index["index.html"], true
	}

	if !ok {
		nethttp.NotFound(w, r)

		return
	}

	content, err := s.files.Open(name)
	if err != nil {
		nethttp.Error(w, "the web client file cannot be read", nethttp.StatusInternalServerError)

		return
	}
	defer content.Close()

	seeker, ok := content.(io.ReadSeeker)
	if !ok {
		nethttp.Error(w, "the web client file cannot be read", nethttp.StatusInternalServerError)

		return
	}

	h.Set("Content-Type", f.contentType)
	h.Set("Cache-Control", f.cacheControl)
	h.Set("ETag", f.etag)

	// A writer without a deadline to move, such as a test's recorder, has
	// no timeout to outlast.
	_ = nethttp.NewResponseController(w).SetWriteDeadline(time.Now().Add(writeFloor + time.Duration(f.size)*time.Second/slowestReader))
	nethttp.ServeContent(w, r, name, time.Time{}, seeker)
}
