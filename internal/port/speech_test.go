package port_test

import (
	"errors"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"gosuda.org/dalbang/internal/port"
)

// TestAudio_duration: a client's playback and the heard cut both count time
// from bytes, so a second is 48000 bytes of 16-bit samples at 24 kHz, and
// half a sample plays no time.
func TestAudio_duration(t *testing.T) {
	cases := []struct {
		bytes int
		want  time.Duration
	}{
		{0, 0},
		{1, 0},
		{2, time.Second / 24000},
		{48000, time.Second},
		{48001, time.Second},
		{14_400_000, 5 * time.Minute},
	}

	for _, tc := range cases {
		if got := port.Audio(make([]byte, tc.bytes)).Duration(); got != tc.want {
			t.Errorf("Duration of %d bytes = %s, want %s", tc.bytes, got, tc.want)
		}
	}
}

// TestRecording_validate: a recording is sent whole to the speech endpoint,
// so it must hold whole samples and fit one request.
func TestRecording_validate(t *testing.T) {
	cases := []struct {
		name  string
		bytes int
		ok    bool
	}{
		{"empty", 0, false},
		{"half a sample", 3, false},
		{"one sample", 2, true},
		{"five minutes", 14_400_000, true},
		{"a sample past five minutes", 14_400_002, false},
	}

	for _, tc := range cases {
		err := port.Recording{Audio: make([]byte, tc.bytes)}.Validate()
		if invalid, ok := errors.AsType[*port.InvalidError](err); tc.ok != (err == nil) || !tc.ok && (!ok || invalid.Field != "audio") {
			t.Errorf("%s: Validate = %v, want ok %t or an invalid audio", tc.name, err, tc.ok)
		}
	}
}

// TestPlayback_refusesMoreSentThanSpoken: the server cannot have sent audio
// it never had, nor a negative amount of it.
func TestPlayback_refusesMoreSentThanSpoken(t *testing.T) {
	for _, d := range [][2]time.Duration{{time.Second, 2 * time.Second}, {time.Second, -1}, {-time.Second, -time.Second}} {
		if _, err := port.NewPlayback(d[0], d[1]); !errors.Is(err, port.ErrPlaybackLength) {
			t.Errorf("NewPlayback(%s, %s) = %v, want ErrPlaybackLength", d[0], d[1], err)
		}
	}
}

// TestPlayback_heardText: the transcript of an interrupted reply keeps the
// words the person heard, worked out by hand for each case.
func TestPlayback_heardText(t *testing.T) {
	const text = "The flight leaves at nine tomorrow"

	cases := []struct {
		name                 string
		spoken, sent, played time.Duration
		text, want           string
		cut                  bool
	}{
		{"all played", 10 * time.Second, 10 * time.Second, 10 * time.Second, text, text, false},
		{"played past the end", 10 * time.Second, 10 * time.Second, time.Minute, text, text, false},
		{"half played ends inside a word", 10 * time.Second, 10 * time.Second, 5 * time.Second, text, "The flight leaves", true},
		{"a share that ends a word keeps it", 34 * time.Second, 34 * time.Second, 10 * time.Second, text, "The flight", true},
		{"the client claims more than was sent", 10 * time.Second, 5 * time.Second, 10 * time.Second, text, "The flight leaves", true},
		{"nothing played", 10 * time.Second, 10 * time.Second, 0, text, "", true},
		{"a negative report", 10 * time.Second, 10 * time.Second, -time.Second, text, "", true},
		{"no whitespace is kept by rune", 4 * time.Second, 4 * time.Second, 2 * time.Second, "明日九時", "明日", true},
		{"Korean words", 10 * time.Second, 10 * time.Second, 6 * time.Second, "내일 아침 아홉 시에", "내일 아침", true},
		{"no audio was not heard", 0, 0, time.Second, text, "", true},
		{"no audio and no words", 0, 0, 0, "", "", false},
	}

	for _, tc := range cases {
		p, err := port.NewPlayback(tc.spoken, tc.sent)
		if err != nil {
			t.Fatalf("%s: NewPlayback: %v", tc.name, err)
		}

		if got, cut := p.HeardText(tc.text, tc.played); got != tc.want || cut != tc.cut {
			t.Errorf("%s: HeardText = %q, %t; want %q, %t", tc.name, got, cut, tc.want, tc.cut)
		}
	}
}

// TestPlayback_heardTextProperties: for random replies and reports, what was
// heard is a prefix of the reply that ends at the end of a word whenever the
// heard share holds a space, never shrinks as more is played, never holds
// more runes than the heard share of the audio covers, and is the whole
// reply once all of it was played.
func TestPlayback_heardTextProperties(t *testing.T) {
	for range 2000 {
		text := randomReply()
		spoken := time.Duration(1 + rand.Int64N(int64(time.Minute)))
		sent := time.Duration(rand.Int64N(int64(spoken) + 1))

		p, err := port.NewPlayback(spoken, sent)
		if err != nil {
			t.Fatalf("NewPlayback(%s, %s): %v", spoken, sent, err)
		}

		var last string
		for played := time.Duration(0); played <= spoken; played += spoken/7 + 1 {
			got := heardText{text: text, last: last, heardFor: min(played, sent), spoken: spoken}
			got.heard, got.cut = p.HeardText(text, played)

			if problem := got.problem(); problem != "" {
				t.Fatalf("HeardText(%q, %s) with %s of %s sent = %q, %t: %s", text, played, sent, spoken, got.heard, got.cut, problem)
			}

			last = got.heard
		}

		whole, _ := port.NewPlayback(spoken, spoken)
		if got, cut := whole.HeardText(text, spoken); got != text || cut {
			t.Fatalf("HeardText(%q) of all %s played = %q, %t; want the whole reply", text, spoken, got, cut)
		}
	}
}

// randomReply joins random words of several scripts with random whitespace.
func randomReply() string {
	words := []string{"a", "word", "알겠습니다", "明日", "nine", "o'clock"}

	var b strings.Builder
	for i := range 1 + rand.IntN(12) {
		if i > 0 {
			b.WriteString([]string{" ", "  ", "\n"}[rand.IntN(3)])
		}

		b.WriteString(words[rand.IntN(len(words))])
	}

	return b.String()
}

// heardText is what HeardText kept of text, heard and cut, with heardFor of
// spoken heard, after it kept last for less played.
type heardText struct {
	text, heard, last string
	cut               bool
	heardFor, spoken  time.Duration
}

// problem says what is wrong with h; empty when nothing is.
func (h heardText) problem() string {
	text, heard, last, cut := h.text, h.heard, h.last, h.cut
	share := int(int64(utf8.RuneCountInString(text)) * int64(h.heardFor) / int64(h.spoken))

	switch {
	case !strings.HasPrefix(text, heard):
		return "not a prefix of the reply"
	case len(heard) < len(last):
		return "shorter than " + strconv.Quote(last) + ", kept for less played"
	case utf8.RuneCountInString(heard) > share:
		return "more runes than the " + strconv.Itoa(share) + " heard"
	case cut != (h.heardFor < h.spoken):
		return "cut does not say whether all was heard"
	case endsInsideWord(text, heard) && strings.ContainsFunc(string([]rune(text)[:share]), unicode.IsSpace):
		return "ends inside a word"
	default:
		return ""
	}
}

// endsInsideWord reports whether heard, a prefix of text, stops between two
// letters of one word.
func endsInsideWord(text, heard string) bool {
	rest := text[len(heard):]
	next, _ := utf8.DecodeRuneInString(rest)
	prev, _ := utf8.DecodeLastRuneInString(heard)

	return heard != "" && rest != "" && !unicode.IsSpace(next) && !unicode.IsSpace(prev)
}
