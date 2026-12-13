//go:build linux || darwin

package gvx_test

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"gosuda.org/dalbang/internal/out/gvx"
	"gosuda.org/dalbang/internal/port"
)

const (
	parentOrigin = "http://127.0.0.1:8001"
	frameOrigin  = "http://127.0.0.1:8002"
	chromiumLog  = "/tmp/chromium.log"
)

type cdpReceipt struct {
	Platform       gvx.Platform `json:"platform"`
	CDPReadyMS     float64      `json:"cdp_ready_after_launch_ms"`
	Browser        string       `json:"browser"`
	FrameOrigins   []string     `json:"frame_origins"`
	PasswordOrigin string       `json:"password_input_frame_origin"`
	InsertedLength int          `json:"inserted_length"`
	ReadBackLength int          `json:"read_back_length"`
	PasswordOK     bool         `json:"password_round_trip_ok"`
	Policy         policy       `json:"policy"`
	// The worker tree once the CDP work is done, Chromium open on the
	// desktop and nothing driving it.
	RSSBytes    int64 `json:"rss_bytes_idle_chromium_open"`
	PSSBytes    int64 `json:"pss_bytes_idle_chromium_open"`
	MaxRSSBytes int64 `json:"threshold_rss_bytes"`
}

// maxIdleRSS is the plan's bound on the memory of a computer idle with
// Chromium open.
const maxIdleRSS = 3 << 30

type policy struct {
	PasswordManagerEnabled string   `json:"PasswordManagerEnabled"`
	QuicAllowed            string   `json:"QuicAllowed"`
	Rows                   []string `json:"rows"`
}

type webrtcReceipt struct {
	Platform      gvx.Platform `json:"platform"`
	Opened        bool         `json:"data_channel_opened"`
	Candidates    int          `json:"ice_candidates"`
	ICEState      string       `json:"ice_connection_state"`
	Error         string       `json:"error,omitempty"`
	ConsoleErrors []string     `json:"console_errors,omitempty"`
	// ChromiumLog holds the lines of Chromium's own log about netlink or
	// unsupported operations, where gvisor#17205 would show.
	ChromiumLog []string `json:"chromium_log_netlink_lines,omitempty"`
}

// browser serves two origins from /workspace/site, opens Chromium on the
// desktop and drives it over CDP through DialGuest.
func (w *wave0) browser(ctx context.Context, comp *gvx.Computer) {
	w.t.Helper()

	rec := &cdpReceipt{Platform: w.cfg.Platform, MaxRSSBytes: maxIdleRSS}
	defer w.writeReceipt("cdp", rec)

	w.serveSite(ctx, comp)

	launched := time.Now()
	w.launch(ctx, comp, "sh -c 'DISPLAY=:1 /usr/local/bin/chromium about:blank >"+chromiumLog+" 2>&1'")

	var version browserVersion

	err := pollUntil(ctx, func() bool {
		v, err := cdpVersion(ctx, comp)
		version = v

		return err == nil
	})
	if err != nil {
		w.t.Fatalf("CDP never answered: %v", err)
	}

	rec.CDPReadyMS, rec.Browser = ms(time.Since(launched)), version.Browser

	page := w.openPage(ctx, comp)
	defer page.close()

	w.passwordFrame(ctx, page, rec)
	w.webRTC(ctx, comp, page)
	rec.Policy = w.policy(ctx, page)

	mem, err := comp.Memory()
	if err != nil {
		w.t.Fatalf("Memory: %v", err)
	}

	rec.RSSBytes, rec.PSSBytes = mem.RSS, mem.PSS

	if rec.RSSBytes > maxIdleRSS {
		w.t.Errorf("RSS with Chromium open = %d bytes, want at most %d", rec.RSSBytes, int64(maxIdleRSS))
	}
}

func (w *wave0) serveSite(ctx context.Context, comp *gvx.Computer) {
	w.t.Helper()

	if err := comp.Import(ctx, port.ImportSpec{Dir: "/workspace"}, w.siteArchive()); err != nil {
		w.t.Fatalf("Import site: %v", err)
	}

	for _, port := range []int{8001, 8002} {
		w.launch(ctx, comp, fmt.Sprintf("python3 -m http.server %d --bind 127.0.0.1 --directory /workspace/site", port))
	}

	for _, port := range []uint16{8001, 8002} {
		err := pollUntil(ctx, func() bool {
			status, err := guestHTTP(ctx, comp, port, "/index.html")
			return err == nil && status == 200
		})
		if err != nil {
			w.t.Fatalf("guest http.server on %d: %v", port, err)
		}
	}
}

// guestHTTP sends one GET to a guest port over DialGuest and returns the
// status.
func guestHTTP(ctx context.Context, comp *gvx.Computer, port uint16, path string) (int, error) {
	conn, err := comp.DialGuest(ctx, port)
	if err != nil {
		return 0, err
	}
	defer conn.Close()

	if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.0\r\nHost: 127.0.0.1:%d\r\n\r\n", path, port); err != nil {
		return 0, err
	}

	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return 0, err
	}

	return resp.StatusCode, resp.Body.Close()
}

// siteArchive is the test pages: a parent on one origin that frames a
// password form on the other, and the screen page.
func (w *wave0) siteArchive() *bytes.Buffer {
	w.t.Helper()

	files := map[string]string{
		"site/index.html":  `<!doctype html><title>parent</title><iframe src="` + frameOrigin + `/frame.html"></iframe>`,
		"site/frame.html":  `<!doctype html><title>frame</title><form><input type="password" name="pw"></form>`,
		"site/screen.html": screenPage,
	}

	var buf bytes.Buffer

	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "site/", Mode: 0o755}); err != nil {
		w.t.Fatal(err)
	}

	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(body))}); err != nil {
			w.t.Fatal(err)
		}

		if _, err := tw.Write([]byte(body)); err != nil {
			w.t.Fatal(err)
		}
	}

	if err := tw.Close(); err != nil {
		w.t.Fatal(err)
	}

	return &buf
}

func (w *wave0) openPage(ctx context.Context, comp *gvx.Computer) *cdpClient {
	w.t.Helper()

	var targets []cdpTarget
	if err := cdpGet(ctx, comp, "/json/list", &targets); err != nil {
		w.t.Fatalf("/json/list: %v", err)
	}

	for _, target := range targets {
		if target.Type != "page" {
			continue
		}

		page, err := dialCDP(ctx, comp, target.WebSocket)
		if err != nil {
			w.t.Fatalf("CDP websocket: %v", err)
		}

		for _, domain := range []string{"Page", "Runtime", "DOM", "Log"} {
			if err := page.call(ctx, domain+".enable", map[string]any{}, nil); err != nil {
				w.t.Fatal(err)
			}
		}

		return page
	}

	w.t.Fatalf("no page target in %+v", targets)

	return nil
}

// navigate loads url and waits for its load event.
func (w *wave0) navigate(ctx context.Context, page *cdpClient, url string) int {
	w.t.Helper()

	from := page.mark()
	if err := page.call(ctx, "Page.navigate", map[string]any{"url": url}, nil); err != nil {
		w.t.Fatal(err)
	}

	loadCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	if _, err := page.waitEvent(loadCtx, from, "Page.loadEventFired", anyEvent); err != nil {
		w.t.Fatal(err)
	}

	return from
}

type domNode struct {
	NodeID          int       `json:"nodeId"`
	NodeName        string    `json:"nodeName"`
	FrameID         string    `json:"frameId"`
	Children        []domNode `json:"children"`
	ContentDocument *domNode  `json:"contentDocument"`
}

// iframe finds the first frame owner below n that has its document inline.
func (n *domNode) iframe() *domNode {
	if n.NodeName == "IFRAME" && n.ContentDocument != nil {
		return n
	}

	for i := range n.Children {
		if f := n.Children[i].iframe(); f != nil {
			return f
		}
	}

	return nil
}

type frameTree struct {
	Frame struct {
		ID             string `json:"id"`
		SecurityOrigin string `json:"securityOrigin"`
	} `json:"frame"`
	ChildFrames []frameTree `json:"childFrames"`
}

func (f frameTree) origins(into map[string]string) {
	into[f.Frame.ID] = f.Frame.SecurityOrigin
	for _, c := range f.ChildFrames {
		c.origins(into)
	}
}

// passwordFrame types a random secret into the cross-origin iframe's
// password input and reads back only its length, in the iframe's context.
func (w *wave0) passwordFrame(ctx context.Context, page *cdpClient, rec *cdpReceipt) {
	w.t.Helper()

	from := w.navigate(ctx, page, parentOrigin+"/index.html")
	origins := w.frameOrigins(ctx, page)

	for _, o := range origins {
		rec.FrameOrigins = append(rec.FrameOrigins, o)
	}

	frameID, inputID := w.passwordInput(ctx, page)

	rec.PasswordOrigin = origins[frameID]
	if rec.PasswordOrigin != frameOrigin {
		w.t.Errorf("password input's frame origin = %q, want %q", rec.PasswordOrigin, frameOrigin)
	}

	secret := rand.Text()
	rec.InsertedLength = len(secret)

	if err := page.call(ctx, "DOM.focus", map[string]any{"nodeId": inputID}, nil); err != nil {
		w.t.Fatal(err)
	}

	if err := page.call(ctx, "Input.insertText", map[string]any{"text": secret}, nil); err != nil {
		w.t.Fatal(err)
	}

	rec.ReadBackLength = w.frameValueLength(ctx, page, from, frameID)
	rec.PasswordOK = rec.ReadBackLength == rec.InsertedLength && rec.PasswordOrigin == frameOrigin

	if rec.ReadBackLength != rec.InsertedLength {
		w.t.Errorf("the password input holds %d characters after inserting %d", rec.ReadBackLength, rec.InsertedLength)
	}
}

// frameOrigins maps each frame of the page to its security origin.
func (w *wave0) frameOrigins(ctx context.Context, page *cdpClient) map[string]string {
	w.t.Helper()

	var tree struct {
		FrameTree frameTree `json:"frameTree"`
	}
	if err := page.call(ctx, "Page.getFrameTree", map[string]any{}, &tree); err != nil {
		w.t.Fatal(err)
	}

	origins := map[string]string{}
	tree.FrameTree.origins(origins)

	return origins
}

// passwordInput finds the password input inside the page's iframe and
// returns the iframe's frame and the input's node.
func (w *wave0) passwordInput(ctx context.Context, page *cdpClient) (string, int) {
	w.t.Helper()

	var doc struct {
		Root domNode `json:"root"`
	}
	if err := page.call(ctx, "DOM.getDocument", map[string]any{"depth": -1, "pierce": true}, &doc); err != nil {
		w.t.Fatal(err)
	}

	owner := doc.Root.iframe()
	if owner == nil {
		w.t.Fatal("no iframe with an inline document in the parent page")
	}

	var input struct {
		NodeID int `json:"nodeId"`
	}
	if err := page.call(ctx, "DOM.querySelector", map[string]any{"nodeId": owner.ContentDocument.NodeID, "selector": "input[type=password]"}, &input); err != nil || input.NodeID == 0 {
		w.t.Fatalf("password input in the iframe: %v (node %d)", err, input.NodeID)
	}

	return owner.FrameID, input.NodeID
}

// frameValueLength evaluates in the default execution context of frameID.
func (w *wave0) frameValueLength(ctx context.Context, page *cdpClient, from int, frameID string) int {
	w.t.Helper()

	created, err := page.waitEvent(ctx, from, "Runtime.executionContextCreated", func(p json.RawMessage) bool {
		var ev struct {
			Context struct {
				AuxData struct {
					FrameID   string `json:"frameId"`
					IsDefault bool   `json:"isDefault"`
				} `json:"auxData"`
			} `json:"context"`
		}

		return json.Unmarshal(p, &ev) == nil && ev.Context.AuxData.FrameID == frameID && ev.Context.AuxData.IsDefault
	})
	if err != nil {
		w.t.Fatal(err)
	}

	var ev struct {
		Context struct {
			ID int `json:"id"`
		} `json:"context"`
	}
	if err := json.Unmarshal(created, &ev); err != nil {
		w.t.Fatal(err)
	}

	var result struct {
		Result struct {
			Value int `json:"value"`
		} `json:"result"`
	}

	err = page.call(ctx, "Runtime.evaluate", map[string]any{
		"expression":    "document.querySelector('input[type=password]').value.length",
		"contextId":     ev.Context.ID,
		"returnByValue": true,
	}, &result)
	if err != nil {
		w.t.Fatal(err)
	}

	return result.Result.Value
}
