package cdp_test

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/out/cdp"
	"gosuda.org/dalbang/internal/port"
)

// The meeting pages the tests serve, each at an address on its platform's
// host, which the test's Chrome resolves to meetingSite.
// A Zoom invite link joins through the web client on app.zoom.us.
var meetingPlatforms = []struct {
	name, host, address, page string
	// speakers says whether the platform's captions name who speaks, and
	// devicesOn whether the page shows its camera and microphone on before
	// the join turns them off.
	speakers, devicesOn bool
}{
	{"Google Meet", "meet.google.com", "https://meet.google.com/abc-defg-hij", "meet.html", true, true},
	{"Microsoft Teams", "teams.microsoft.com", "https://teams.microsoft.com/l/meetup-join/19%3ameeting_test%40thread.v2/0", "teams.html", true, true},
	{"Zoom", "app.zoom.us", "https://zoom.us/j/96722746600?pwd=passcode", "zoom.html", false, false},
}

// meetingSite serves testdata/meeting over TLS: each platform host gets its
// page at any path, and what the pages post to /record is kept by host.
type meetingSite struct {
	server *httptest.Server

	mu sync.Mutex
	// +checklocks:mu
	records map[string][]pageRecord
	// script, when set, is served in place of testdata/meeting/captions.json.
	//
	// +checklocks:mu
	script []byte
}

// play makes every page show the captions of script in place of the ones in
// testdata/meeting/captions.json.
func (s *meetingSite) play(script []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.script = script
}

func (s *meetingSite) playing() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.script
}

// scripted serves the captions a test made the pages play in place of
// captions.json, when it made some, and files otherwise.
func (s *meetingSite) scripted(files http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		script := s.playing()
		if r.URL.Path != "/captions.json" || script == nil {
			files.ServeHTTP(w, r)

			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(script)
	})
}

// pageRecord is one event a page posted: a device it turned on or off, or
// the name it was asked to join as.
type pageRecord struct {
	Device string  `json:"device"`
	On     bool    `json:"on"`
	Joined *string `json:"joined"`
}

func newMeetingSite(t *testing.T) *meetingSite {
	t.Helper()

	s := &meetingSite{records: map[string][]pageRecord{}}
	files := s.scripted(http.FileServerFS(os.DirFS("testdata/meeting")))

	s.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/record":
			var rec pageRecord
			if json.UnmarshalRead(r.Body, &rec) == nil {
				s.mu.Lock()
				s.records[r.Host] = append(s.records[r.Host], rec)
				s.mu.Unlock()
			}
		case r.URL.Path == "/stage.js" || r.URL.Path == "/captions.json" || strings.HasPrefix(r.URL.Path, "/recorded/"):
			files.ServeHTTP(w, r)
		default:
			for _, p := range meetingPlatforms {
				if r.Host == p.host {
					http.ServeFileFS(w, r, os.DirFS("testdata/meeting"), p.page)

					return
				}
			}

			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.server.Close)

	return s
}

func (s *meetingSite) recorded(host string) []pageRecord {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.records[host])
}

// startMeetingChrome starts a headless Chrome like startChrome does, which
// resolves every platform host to site and trusts site's certificate.
func startMeetingChrome(t *testing.T, site *meetingSite) chrome {
	t.Helper()

	binary, err := exec.LookPath("google-chrome")
	if err != nil {
		t.Skip("no google-chrome on PATH: the meeting integration test needs a Chrome binary")
	}

	_, sitePort, _ := net.SplitHostPort(site.server.Listener.Addr().String())

	var rules []string
	for _, p := range meetingPlatforms {
		rules = append(rules, fmt.Sprintf("MAP %s:443 127.0.0.1:%s", p.host, sitePort))
	}

	spki := sha256.Sum256(site.server.Certificate().RawSubjectPublicKeyInfo)
	announced := &devtoolsAnnouncement{port: make(chan string, 1)}

	cmd := exec.CommandContext(t.Context(), binary,
		"--headless=new", "--remote-debugging-port=0", "--user-data-dir="+t.TempDir(),
		"--no-first-run", "--no-default-browser-check", "--password-store=basic",
		"--host-resolver-rules="+strings.Join(rules, ","),
		"--ignore-certificate-errors-spki-list="+base64.StdEncoding.EncodeToString(spki[:]), "about:blank")
	cmd.Stderr = announced
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second

	if err := cmd.Start(); err != nil {
		t.Fatalf("start Chrome: %v", err)
	}

	t.Cleanup(func() { _ = cmd.Wait() })

	select {
	case p := <-announced.port:
		return chrome{devtoolsPort: p}
	case <-time.After(30 * time.Second):
		t.Fatal("Chrome did not announce its DevTools port within 30s")

		return chrome{}
	}
}

func dialChromeMeeting(t *testing.T, c chrome) port.Meeting {
	t.Helper()

	m, err := cdp.Dialer{}.DialMeeting(bounded(t), c)
	if err != nil {
		t.Fatalf("DialMeeting: %v", err)
	}

	t.Cleanup(func() { _ = m.Close() })

	return m
}

// expectedCaptions is what captions.json makes each platform show: a line
// for each utterance with text but the last, which is still being said.
func expectedCaptions(t *testing.T, speakers bool) []port.Caption {
	t.Helper()

	raw, err := os.ReadFile("testdata/meeting/captions.json")
	if err != nil {
		t.Fatal(err)
	}

	var script struct {
		Utterances []struct {
			Speaker string   `json:"speaker"`
			Says    []string `json:"says"`
		} `json:"utterances"`
	}

	if err := json.Unmarshal(raw, &script); err != nil {
		t.Fatal(err)
	}

	var want []port.Caption

	for _, u := range script.Utterances[:len(script.Utterances)-1] {
		text := u.Says[len(u.Says)-1]
		if text == "" {
			continue
		}

		c := port.Caption{Seq: len(want) + 1, Text: port.UntrustedText(text)}
		if speakers {
			c.Speaker = port.UntrustedText(u.Speaker)
		}

		want = append(want, c)
	}

	return want
}

// readCaptions reads lines after after on a connection of its own until it
// has want of them, at least once, and returns them with the tab they came
// from.
func readCaptions(t *testing.T, c chrome, after, want int) port.CaptionRead {
	t.Helper()

	m := dialChromeMeeting(t, c)
	defer func() { _ = m.Close() }()

	var read port.CaptionRead

	deadline := time.Now().Add(30 * time.Second)
	for first := true; first || (len(read.Lines) < want && time.Now().Before(deadline)); first = false {
		got, err := m.Captions(bounded(t), after+len(read.Lines))
		if err != nil {
			t.Fatalf("Captions(%d): %v", after+len(read.Lines), err)
		}

		read.Tab = got.Tab
		read.Lines = append(read.Lines, got.Lines...)

		time.Sleep(50 * time.Millisecond)
	}

	return read
}

// TestMeeting_chromeJoinsAndReadsCaptions joins each platform's reproduced
// page in a real Chrome, then reads the captions it plays across three
// connections. The meeting tab stays out of the browser tool's way, behind
// the tab in front. The lines must be the script's finished utterances,
// numbered from 1 without a gap, the same on every connection; the page
// must have seen the name, and its camera and microphone turned off if they
// were on, and never on again.
func TestMeeting_chromeJoinsAndReadsCaptions(t *testing.T) {
	site := newMeetingSite(t)
	c := startMeetingChrome(t, site)

	for _, p := range meetingPlatforms {
		t.Run(p.name, func(t *testing.T) {
			m := dialChromeMeeting(t, c)
			if err := m.JoinMeeting(bounded(t), p.address, "Dal Bot"); err != nil {
				t.Fatalf("JoinMeeting: %v", err)
			}

			_ = m.Close()

			b, err := cdp.Dialer{}.DialBrowser(bounded(t), c)
			if err != nil {
				t.Fatalf("DialBrowser: %v", err)
			}

			if front := activeTabWithin(t, b); front.URL != "about:blank" {
				t.Errorf("the tab in front is %s, want the one that was before the join", front.URL)
			}

			_ = b.Close()

			want := expectedCaptions(t, p.speakers)
			read := readCaptions(t, c, 0, len(want))
			checkCaptions(t, read.Lines, want)
			checkCaptions(t, readCaptions(t, c, 2, len(want)-2).Lines, want[2:])

			if tab := meetingTabOf(t, c, p.host); read.Tab != tab {
				t.Errorf("the captions came from tab %q, want the meeting tab %q that /json/list gives", read.Tab, tab)
			}

			if more := readCaptions(t, c, len(want), 0); len(more.Lines) != 0 {
				t.Errorf("Captions(%d) on a new connection = %+v, want none", len(want), more.Lines)
			}

			checkPageSaw(t, site.recorded(p.host), p.devicesOn)
			leaves(t, c, p.host)
		})
	}
}

// longCaptions is what TestMeeting_chromeKeepsLongCaptionsWhole plays: a
// line whose speaker and text a random value crosses the caps of what a task
// is shown at, a text past what a read keeps, and fillers that together are
// more than one read takes.
type longCaptions struct {
	speaker, text, huge string
	fillers, fillerLen  int
}

// firstRead is how many lines the first read of longCaptions gives: a read
// takes at most captionReadBudget (1 << 20) characters, which the first two
// lines and sixteen fillers fit and a seventeenth does not.
const firstRead = 18

func (l longCaptions) finished() int { return 2 + l.fillers }

func (l longCaptions) script(t *testing.T) []byte {
	t.Helper()

	type utterance struct {
		Speaker string   `json:"speaker"`
		Says    []string `json:"says"`
	}

	utterances := []utterance{{l.speaker, []string{l.text}}, {"Ben", []string{l.huge}}}
	for range l.fillers {
		utterances = append(utterances, utterance{"Ben", []string{strings.Repeat("f", l.fillerLen)}})
	}

	// The last utterance is the one the meeting is still saying.
	script, err := json.Marshal(map[string]any{"utterances": append(utterances, utterance{"Ada", []string{"and so on"}})})
	if err != nil {
		t.Fatal(err)
	}

	return script
}

// read waits for the last finished line, then reads them all, over as many
// reads as the budget needs, and returns them with the size of the first.
func (l longCaptions) read(t *testing.T, c chrome, m port.Meeting) ([]port.Caption, int) {
	t.Helper()

	if last := readCaptions(t, c, l.finished()-1, 1); len(last.Lines) != 1 {
		t.Fatal("the last finished line never came")
	}

	first, err := m.Captions(bounded(t), 0)
	if err != nil {
		t.Fatalf("Captions(0): %v", err)
	}

	rest := readCaptions(t, c, len(first.Lines), l.finished()-len(first.Lines))

	return slices.Concat(first.Lines, rest.Lines), len(first.Lines)
}

func (l longCaptions) check(t *testing.T, lines []port.Caption, first int) {
	t.Helper()

	if first != firstRead || len(lines) != l.finished() {
		t.Fatalf("the first read gave %d lines and the reads %d, want %d and %d: as many as a read's budget holds, then the rest", first, len(lines), firstRead, l.finished())
	}

	l.checkAcrossTheCaps(t, lines[0])
	checkPastWhatAReadKeeps(t, lines[1])
	l.checkFiller(t, lines[len(lines)-1])
}

// checkAcrossTheCaps checks that the line the value crosses the caps of
// comes back whole and uncut.
func (l longCaptions) checkAcrossTheCaps(t *testing.T, line port.Caption) {
	t.Helper()

	if string(line.Speaker) != l.speaker || string(line.Text) != l.text || line.SpeakerCut || line.TextCut {
		t.Errorf("the line with the value across the caps has %d bytes of speaker, cut %t, and %d of text, cut %t; want both whole and uncut",
			len(line.Speaker), line.SpeakerCut, len(line.Text), line.TextCut)
	}
}

// checkPastWhatAReadKeeps checks that a text past port.MaxCaptionReadBytes
// comes back cut there, and says so.
func checkPastWhatAReadKeeps(t *testing.T, line port.Caption) {
	t.Helper()

	if len(line.Text) != port.MaxCaptionReadBytes || !line.TextCut || line.SpeakerCut {
		t.Errorf("the text past the cap has %d bytes, cut %t, and its speaker is cut %t; want %d bytes, cut", len(line.Text), line.TextCut, line.SpeakerCut, port.MaxCaptionReadBytes)
	}
}

func (l longCaptions) checkFiller(t *testing.T, line port.Caption) {
	t.Helper()

	if len(line.Text) != l.fillerLen || line.TextCut {
		t.Errorf("the last filler has %d bytes, cut %t; want %d, whole", len(line.Text), line.TextCut, l.fillerLen)
	}
}

// TestMeeting_chromeKeepsLongCaptionsWhole: a caption line longer than what a
// task is shown, with a random value across the 256th character of its
// speaker and the 4,096th of its text, comes back whole and uncut, so the
// server can mask it before it cuts it; a text past port.MaxCaptionReadBytes
// comes back cut there and says so; and lines too large for one read come
// over several, numbered without a gap.
func TestMeeting_chromeKeepsLongCaptionsWhole(t *testing.T) {
	value := rand.Text()
	l := longCaptions{
		speaker: strings.Repeat("S", 250) + value, text: strings.Repeat("t", 4090) + value + " and on",
		huge: strings.Repeat("h", port.MaxCaptionReadBytes+1000), fillers: 20, fillerLen: 60_000,
	}

	site := newMeetingSite(t)
	site.play(l.script(t))

	c := startMeetingChrome(t, site)
	m := dialChromeMeeting(t, c)

	if err := m.JoinMeeting(bounded(t), meetingPlatforms[0].address, "Dal Bot"); err != nil {
		t.Fatalf("JoinMeeting: %v", err)
	}

	lines, first := l.read(t, c, m)
	l.check(t, lines, first)
}

// meetingTabOf returns the ID Chrome gives the page of the meeting at host.
func meetingTabOf(t *testing.T, c chrome, host string) port.TabID {
	t.Helper()

	var listed []struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		URL  string `json:"url"`
	}

	if err := json.Unmarshal(c.request(bounded(t), t, http.MethodGet, "/json/list"), &listed); err != nil {
		t.Fatalf("/json/list: %v", err)
	}

	for _, p := range listed {
		if p.Type == "page" && strings.Contains(p.URL, host) {
			return port.TabID(p.ID)
		}
	}

	t.Fatalf("no page of %s in /json/list", host)

	return ""
}

func checkCaptions(t *testing.T, lines, want []port.Caption) {
	t.Helper()

	if len(lines) != len(want) {
		t.Fatalf("read %d caption lines, want %d: %+v", len(lines), len(want), lines)
	}

	for i, l := range lines {
		if l.Seq != want[i].Seq || l.Speaker != want[i].Speaker || l.Text != want[i].Text || l.At.IsZero() {
			t.Errorf("line %d = %+v, want %+v", i, l, want[i])
		}
	}
}

// checkPageSaw checks the page's records: one join as "Dal Bot", and each
// device on at first, when startedOn, then off, and never on again.
func checkPageSaw(t *testing.T, records []pageRecord, startedOn bool) {
	t.Helper()

	var joins []string

	last := map[string][]bool{}

	for _, r := range records {
		if r.Joined != nil {
			joins = append(joins, *r.Joined)

			continue
		}

		last[r.Device] = append(last[r.Device], r.On)
	}

	if !slices.Equal(joins, []string{"Dal Bot"}) {
		t.Errorf("the page saw joins as %q, want one as Dal Bot", joins)
	}

	want := []bool{false}
	if startedOn {
		want = []bool{true, false}
	}

	for _, device := range []string{"camera", "microphone"} {
		if seen := last[device]; !slices.Equal(seen, want) {
			t.Errorf("the %s went %v, want %v", device, seen, want)
		}
	}
}

// leaves leaves the meeting on a new connection and checks that its tab is
// gone and no meeting is left.
func leaves(t *testing.T, c chrome, host string) {
	t.Helper()

	if err := dialChromeMeeting(t, c).LeaveMeeting(bounded(t)); err != nil {
		t.Fatalf("LeaveMeeting: %v", err)
	}

	if list := c.request(bounded(t), t, http.MethodGet, "/json/list"); strings.Contains(string(list), host) {
		t.Errorf("after LeaveMeeting the browser lists %s", list)
	}

	if _, err := dialChromeMeeting(t, c).Captions(bounded(t), 0); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("Captions after LeaveMeeting = %v, want ErrNotFound", err)
	}
}

// TestMeeting_chromeRefusedJoinClosesItsTab: a meeting that refuses the
// bot after it asks ends the join with ErrMeetingNotAdmitted, and its tab is
// gone.
func TestMeeting_chromeRefusedJoinClosesItsTab(t *testing.T) {
	site := newMeetingSite(t)
	c := startMeetingChrome(t, site)

	for _, p := range meetingPlatforms {
		t.Run(p.name, func(t *testing.T) {
			refusing := p.address + "?refuse"
			if strings.Contains(p.address, "?") {
				refusing = p.address + "&refuse"
			}

			err := dialChromeMeeting(t, c).JoinMeeting(bounded(t), refusing, "Dal Bot")
			if !errors.Is(err, port.ErrMeetingNotAdmitted) {
				t.Fatalf("JoinMeeting = %v, want ErrMeetingNotAdmitted", err)
			}

			if list := c.request(bounded(t), t, http.MethodGet, "/json/list"); strings.Contains(string(list), p.host) {
				t.Errorf("after a refused join the browser lists %s", list)
			}
		})
	}
}

// TestMeeting_chromeReadsRecordedPages reads pages recorded from the
// platforms themselves (testdata/meeting/README.md) with their tables:
// each must read as the state it was recorded in.
func TestMeeting_chromeReadsRecordedPages(t *testing.T) {
	site := newMeetingSite(t)
	c := startMeetingChrome(t, site)

	cases := []struct {
		host, file string
		want       cdp.ProbedPage
	}{
		{"app.zoom.us", "zoom-prejoin.html", cdp.ProbedPage{State: "prejoin"}},
		{"app.zoom.us", "zoom-prejoin-mic-on.html", cdp.ProbedPage{State: "prejoin", MicOn: true}},
		{"app.zoom.us", "zoom-bot-blocked.html", cdp.ProbedPage{State: "refused"}},
		{"teams.microsoft.com", "teams-prejoin.html", cdp.ProbedPage{State: "prejoin"}},
		{"teams.microsoft.com", "teams-lobby.html", cdp.ProbedPage{State: "lobby"}},
		{"meet.google.com", "meet-cant-join.html", cdp.ProbedPage{State: "refused"}},
	}

	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			address := "https://" + path.Join(tc.host, "recorded", tc.file)

			got, err := cdp.ProbeMeeting(bounded(t), dialChromeMeeting(t, c), address)
			if err != nil || got != tc.want {
				t.Errorf("ProbeMeeting(%s) = %+v, %v; want %+v", tc.file, got, err, tc.want)
			}
		})
	}
}
