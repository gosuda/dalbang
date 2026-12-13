//go:build linux || darwin

package gvx_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"gosuda.org/dalbang/internal/out/gvx"
	"gosuda.org/dalbang/internal/port"
)

// loopbackRTC opens a data channel between two peer connections in the page
// and counts the ICE candidates gathered on the way.
const loopbackRTC = `(async () => {
  const res = {opened: false, candidates: 0, iceState: "", error: ""};
  try {
    const a = new RTCPeerConnection(), b = new RTCPeerConnection();
    const relay = (to) => (e) => {
      if (!e.candidate) return;
      res.candidates++;
      to.addIceCandidate(e.candidate).catch((err) => { res.error = String(err); });
    };
    a.onicecandidate = relay(b);
    b.onicecandidate = relay(a);
    const dc = a.createDataChannel("probe");
    const opened = new Promise((resolve) => {
      dc.onopen = () => resolve(true);
      setTimeout(() => resolve(false), 10000);
    });
    await a.setLocalDescription(await a.createOffer());
    await b.setRemoteDescription(a.localDescription);
    await b.setLocalDescription(await b.createAnswer());
    await a.setRemoteDescription(b.localDescription);
    res.opened = await opened;
    res.iceState = a.iceConnectionState;
  } catch (e) {
    res.error = String(e);
  }
  return res;
})()`

func (w *wave0) webRTC(ctx context.Context, comp *gvx.Computer, page *cdpClient) {
	w.t.Helper()

	rec := &webrtcReceipt{Platform: w.cfg.Platform}
	defer w.writeReceipt("webrtc", rec)

	from := page.mark()

	var result struct {
		Result struct {
			Value struct {
				Opened     bool   `json:"opened"`
				Candidates int    `json:"candidates"`
				ICEState   string `json:"iceState"`
				Error      string `json:"error"`
			} `json:"value"`
		} `json:"result"`
	}

	evalCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	err := page.call(evalCtx, "Runtime.evaluate", map[string]any{
		"expression": loopbackRTC, "awaitPromise": true, "returnByValue": true,
	}, &result)
	if err != nil {
		w.t.Fatalf("WebRTC loopback: %v", err)
	}

	v := result.Result.Value
	rec.Opened, rec.Candidates, rec.ICEState, rec.Error = v.Opened, v.Candidates, v.ICEState, v.Error
	rec.ConsoleErrors = consoleErrors(page.eventsSince(from))

	var log strings.Builder

	_, _ = comp.Exec(ctx, port.ExecSpec{Argv: []string{"grep", "-i", "-m", "20", "-E", "netlink|not supported|EOPNOTSUPP|network_change", chromiumLog}, Stdout: &log})
	for line := range strings.Lines(log.String()) {
		rec.ChromiumLog = append(rec.ChromiumLog, strings.TrimSpace(line))
	}
}

// consoleErrors collects the page's error-level console and log entries.
func consoleErrors(events []cdpMessage) []string {
	var out []string

	for _, ev := range events {
		switch ev.Method {
		case "Log.entryAdded":
			var p struct {
				Entry struct {
					Level string `json:"level"`
					Text  string `json:"text"`
				} `json:"entry"`
			}
			if json.Unmarshal(ev.Params, &p) == nil && p.Entry.Level == "error" {
				out = append(out, p.Entry.Text)
			}
		case "Runtime.consoleAPICalled":
			var p struct {
				Type string            `json:"type"`
				Args []json.RawMessage `json:"args"`
			}
			if json.Unmarshal(ev.Params, &p) == nil && p.Type == "error" {
				out = append(out, string(slices.Concat(p.Args...)))
			}
		}
	}

	return out
}

// policyRows walks chrome://policy, shadow roots included, and returns each
// policy name with the five cells that follow it: value, source, scope,
// level and status.
const policyRows = `(() => {
  const texts = [];
  const walk = (n) => {
    if (n.nodeType === Node.TEXT_NODE) {
      const s = n.textContent.trim();
      if (s) texts.push(s);
      return;
    }
    if (n.shadowRoot) walk(n.shadowRoot);
    for (const c of n.childNodes) walk(c);
  };
  walk(document.documentElement);
  const row = (name) => {
    const i = texts.indexOf(name);
    return i < 0 ? [] : texts.slice(i, i + 6);
  };
  return {password: row("PasswordManagerEnabled"), quic: row("QuicAllowed")};
})()`

func (w *wave0) policy(ctx context.Context, page *cdpClient) policy {
	w.t.Helper()

	w.navigate(ctx, page, "chrome://policy")

	var rows struct {
		Password []string `json:"password"`
		QUIC     []string `json:"quic"`
	}

	// The page fills its table after load.
	pollCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	err := pollUntil(pollCtx, func() bool {
		var result struct {
			Result struct {
				Value json.RawMessage `json:"value"`
			} `json:"result"`
		}

		err := page.call(pollCtx, "Runtime.evaluate", map[string]any{"expression": policyRows, "returnByValue": true}, &result)

		return err == nil && json.Unmarshal(result.Result.Value, &rows) == nil && len(rows.Password) > 1 && len(rows.QUIC) > 1
	})
	if err != nil {
		w.t.Errorf("chrome://policy never listed the policies: %v", err)
		return policy{}
	}

	got := policy{
		PasswordManagerEnabled: rows.Password[1],
		QuicAllowed:            rows.QUIC[1],
		Rows:                   []string{strings.Join(rows.Password, " | "), strings.Join(rows.QUIC, " | ")},
	}

	if got.PasswordManagerEnabled != "false" || got.QuicAllowed != "false" {
		w.t.Errorf("policy = %+v, want both false", got)
	}

	return got
}
