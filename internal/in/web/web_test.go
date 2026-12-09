package web_test

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	nethttp "net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"gosuda.org/dalbang/internal/in/web"
)

const (
	immutable = "public, max-age=31536000, immutable"
	noCache   = "no-cache"
)

// build is a Flutter web build in miniature: an entrypoint and an asset
// with content hashes in their names, files without one, and the bookkeeping
// file flutter build leaves.
func build() fstest.MapFS {
	return fstest.MapFS{
		"index.html":                {Data: []byte("<!DOCTYPE html><title>dalbang</title>")},
		"flutter_bootstrap.js":      {Data: []byte("bootstrap")},
		"flutter_service_worker.js": {Data: []byte("worker")},
		"main.dart.0a1b2c3d.js":     {Data: []byte("main")},
		"assets/NOTICES.4e5f6a7b":   {Data: []byte("notices")},
		"canvaskit/canvaskit.wasm":  {Data: []byte("\x00asm")},
		"manifest.json":             {Data: []byte("{}")},
		"icons/Icon-192.png":        {Data: []byte("png")},
		".last_build_id":            {Data: []byte("id")},
		"precache_manifest.json": {Data: []byte(`{"version":1,"entries":[
			{"url":"main.dart.0a1b2c3d.js","hash":"0a1b2c3d","urlHashed":true},
			{"url":"assets/NOTICES.4e5f6a7b","hash":"4e5f6a7b","urlHashed":true},
			{"url":"canvaskit/canvaskit.wasm","hash":"9c8d7e6f","urlHashed":false}]}`)},
	}
}

func newSite(t *testing.T, files fs.FS) nethttp.Handler {
	t.Helper()

	h, err := web.New(files)
	if err != nil {
		t.Fatal(err)
	}

	return h
}

func get(t *testing.T, h nethttp.Handler, path string, header ...string) *httptest.ResponseRecorder {
	t.Helper()

	r := httptest.NewRequestWithContext(t.Context(), nethttp.MethodGet, path, nil)
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)

	return rec
}

func TestNew_servesFilesWithTheirTypeAndCachePolicy(t *testing.T) {
	t.Parallel()

	cases := []struct {
		path, wantBody, wantType, wantCache string
	}{
		{"/", "<!DOCTYPE html><title>dalbang</title>", "text/html; charset=utf-8", noCache},
		{"/index.html", "<!DOCTYPE html><title>dalbang</title>", "text/html; charset=utf-8", noCache},
		{"/flutter_bootstrap.js", "bootstrap", "text/javascript; charset=utf-8", noCache},
		{"/flutter_service_worker.js", "worker", "text/javascript; charset=utf-8", noCache},
		{"/main.dart.0a1b2c3d.js", "main", "text/javascript; charset=utf-8", immutable},
		{"/assets/NOTICES.4e5f6a7b", "notices", "application/octet-stream", immutable},
		{"/canvaskit/canvaskit.wasm", "\x00asm", "application/wasm", noCache},
		{"/manifest.json", "{}", "application/json", noCache},
		{"/icons/Icon-192.png", "png", "image/png", noCache},
	}

	h := newSite(t, build())

	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()

			rec := get(t, h, tc.path)
			if rec.Code != nethttp.StatusOK || rec.Body.String() != tc.wantBody {
				t.Errorf("GET %s = %d %q, want 200 %q", tc.path, rec.Code, rec.Body, tc.wantBody)
			}

			if got := rec.Header().Get("Content-Type"); got != tc.wantType {
				t.Errorf("Content-Type = %q, want %q", got, tc.wantType)
			}

			if got := rec.Header().Get("Cache-Control"); got != tc.wantCache {
				t.Errorf("Cache-Control = %q, want %q", got, tc.wantCache)
			}
		})
	}
}

func TestNew_revalidatesByContent(t *testing.T) {
	t.Parallel()

	h := newSite(t, build())

	etag := get(t, h, "/flutter_bootstrap.js").Header().Get("ETag")
	if etag == "" {
		t.Fatal("no ETag on a file served with no-cache")
	}

	if rec := get(t, h, "/flutter_bootstrap.js", "If-None-Match", etag); rec.Code != nethttp.StatusNotModified {
		t.Errorf("GET with the current ETag = %d, want 304", rec.Code)
	}

	changed := build()
	changed["flutter_bootstrap.js"] = &fstest.MapFile{Data: []byte("bootstrap of the next build")}

	if rec := get(t, newSite(t, changed), "/flutter_bootstrap.js", "If-None-Match", etag); rec.Code != nethttp.StatusOK {
		t.Errorf("GET of changed content with the old ETag = %d, want 200", rec.Code)
	}
}

// TestNew_outlastsTheServersWriteTimeout: a large file reaches a reader
// too slow to take it within the server's write timeout, as CanvasKit's
// wasm reaches a browser on a weak link, whole.
func TestNew_outlastsTheServersWriteTimeout(t *testing.T) {
	wasm := bytes.Repeat([]byte("\x00asm"), 4<<20)
	files := build()
	files["canvaskit/canvaskit.wasm"] = &fstest.MapFile{Data: wasm}

	srv := httptest.NewUnstartedServer(newSite(t, files))
	srv.Config.WriteTimeout = 200 * time.Millisecond
	srv.Start()
	t.Cleanup(srv.Close)

	req, err := nethttp.NewRequestWithContext(t.Context(), nethttp.MethodGet, srv.URL+"/canvaskit/canvaskit.wasm", nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	// 64 reads of 256 KiB, 20 ms apart: over a second for 16 MiB.
	var got bytes.Buffer

	chunk := make([]byte, 256<<10)
	for {
		n, err := io.ReadFull(resp.Body, chunk)
		got.Write(chunk[:n])

		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) && got.Len() == len(wasm) {
			break
		}

		if err != nil {
			t.Fatalf("after %d of %d bytes: %v", got.Len(), len(wasm), err)
		}

		time.Sleep(20 * time.Millisecond)
	}

	if !bytes.Equal(got.Bytes(), wasm) {
		t.Errorf("the reader got %d of %d bytes", got.Len(), len(wasm))
	}
}

func TestNew_answersClientRoutesWithIndex(t *testing.T) {
	t.Parallel()

	h := newSite(t, build())

	for _, path := range []string{"/bots/42", "/settings", "/canvaskit"} {
		rec := get(t, h, path)
		if rec.Code != nethttp.StatusOK || rec.Body.String() != "<!DOCTYPE html><title>dalbang</title>" ||
			rec.Header().Get("Cache-Control") != noCache {
			t.Errorf("GET %s = %d %q %q, want index.html with no-cache", path, rec.Code, rec.Body, rec.Header().Get("Cache-Control"))
		}
	}

	for _, path := range []string{"/main.dart.js", "/canvaskit/missing.wasm", "/.last_build_id"} {
		if rec := get(t, h, path); rec.Code != nethttp.StatusNotFound {
			t.Errorf("GET %s = %d, want 404 for a file the build lacks or keeps to itself", path, rec.Code)
		}
	}
}

func TestNew_setsSecurityHeaders(t *testing.T) {
	t.Parallel()

	h := newSite(t, build())

	for _, path := range []string{"/", "/bots/42", "/main.dart.0a1b2c3d.js", "/missing.js"} {
		got := get(t, h, path).Header()

		csp := got.Get("Content-Security-Policy")
		for _, directive := range []string{"default-src 'self'", "script-src 'self' 'wasm-unsafe-eval';", "frame-ancestors 'none'", "object-src 'none'"} {
			if !strings.Contains(csp, directive) {
				t.Errorf("GET %s: Content-Security-Policy %q lacks %q", path, csp, directive)
			}
		}

		if slices.Contains(strings.Fields(strings.ReplaceAll(csp, ";", " ")), "'unsafe-eval'") {
			t.Errorf("GET %s: Content-Security-Policy %q allows eval", path, csp)
		}

		if got.Get("X-Content-Type-Options") != "nosniff" || got.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("GET %s: X-Content-Type-Options %q, Referrer-Policy %q, want nosniff and no-referrer",
				path, got.Get("X-Content-Type-Options"), got.Get("Referrer-Policy"))
		}
	}
}

func TestNew_refusesAnUnusableBuild(t *testing.T) {
	t.Parallel()

	noIndex := build()
	delete(noIndex, "index.html")

	badManifest := build()
	badManifest["precache_manifest.json"] = &fstest.MapFile{Data: []byte("{")}

	for name, files := range map[string]fs.FS{"no index.html": noIndex, "malformed manifest": badManifest} {
		if _, err := web.New(files); err == nil {
			t.Errorf("%s: New succeeded, want an error", name)
		}
	}
}

// TestHandler_servesTheEmbeddedBuildOrSaysHowToBuildIt reads the expected
// page from disk: the Flutter build when scripts/build-web.sh has run, else
// the page that names the command.
func TestHandler_servesTheEmbeddedBuildOrSaysHowToBuildIt(t *testing.T) {
	t.Parallel()

	want, err := os.ReadFile("dist/web/index.html")
	if errors.Is(err, fs.ErrNotExist) {
		want, err = os.ReadFile("dist/not-built/index.html")
		if !bytes.Contains(want, []byte("scripts/build-web.sh")) {
			t.Error("the page of a binary without the web client does not name scripts/build-web.sh")
		}
	}

	if err != nil {
		t.Fatal(err)
	}

	h, err := web.Handler()
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{"/", "/bots/42"} {
		if rec := get(t, h, path); rec.Code != nethttp.StatusOK || !bytes.Equal(rec.Body.Bytes(), want) {
			t.Errorf("GET %s = %d with %d bytes, want 200 with the %d bytes of the embedded index.html", path, rec.Code, rec.Body.Len(), len(want))
		}
	}
}

// TestHandler_servesTheFlutterEntrypoint runs when scripts/build-web.sh has
// put a build in dist/web. The entrypoint carries its content hash in its
// name, so the test finds it on disk.
func TestHandler_servesTheFlutterEntrypoint(t *testing.T) {
	t.Parallel()

	entrypoints, err := filepath.Glob("dist/web/main.dart.*.js")
	if err != nil {
		t.Fatal(err)
	}

	if len(entrypoints) != 1 {
		t.Skipf("no web build in dist/web (found %d entrypoints); run scripts/build-web.sh", len(entrypoints))
	}

	want, err := os.ReadFile(entrypoints[0])
	if err != nil {
		t.Fatal(err)
	}

	h, err := web.Handler()
	if err != nil {
		t.Fatal(err)
	}

	rec := get(t, h, "/"+filepath.Base(entrypoints[0]))
	if rec.Code != nethttp.StatusOK || !bytes.Equal(rec.Body.Bytes(), want) {
		t.Fatalf("GET /%s = %d with %d bytes, want 200 with the %d bytes on disk", filepath.Base(entrypoints[0]), rec.Code, rec.Body.Len(), len(want))
	}

	if got := rec.Header().Get("Content-Type"); got != "text/javascript; charset=utf-8" {
		t.Errorf("Content-Type = %q, want text/javascript", got)
	}

	if got := rec.Header().Get("Cache-Control"); got != immutable {
		t.Errorf("Cache-Control = %q, want %q", got, immutable)
	}
}
