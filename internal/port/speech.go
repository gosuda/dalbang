package port

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"math/big"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Audio is speech as dalbang carries it on every path: 16-bit signed
// little-endian PCM, one channel, at AudioSampleRate. Clients record and
// play it as it is, and the Speech and Realtime adapters convert it to and
// from whatever their provider takes, so no other format crosses a port.
type Audio []byte

// AudioSampleRate is the rate of Audio in samples a second: the rate
// OpenAI's realtime and pcm speech formats use, so the common case needs no
// resampling.
const AudioSampleRate = 24000

// Duration is how long a plays: its whole samples at AudioSampleRate.
func (a Audio) Duration() time.Duration {
	return time.Duration(len(a)/2) * time.Second / AudioSampleRate
}

// check rejects audio that is empty, holds half a sample, or plays longer
// than limit.
func (a Audio) check(field string, limit time.Duration) error {
	switch {
	case len(a) == 0:
		return &InvalidError{Field: field, Reason: "must not be empty"}
	case len(a)%2 != 0:
		return &InvalidError{Field: field, Reason: "must be 16-bit PCM, two bytes a sample"}
	case a.Duration() > limit:
		return &InvalidError{Field: field, Reason: fmt.Sprintf("must last at most %s", limit)}
	default:
		return nil
	}
}

// MaxRecording bounds one dictation or voice memo. Five minutes of Audio is
// 14,400,000 bytes, under the 25 MB OpenAI's transcription route takes, so
// one recording is one request to the speech endpoint.
const MaxRecording = 5 * time.Minute

// Recording is one thing a person said into a client, sent whole: a
// dictation or a voice memo.
type Recording struct {
	Audio Audio
}

// Validate rejects audio that is empty, holds half a sample, or lasts longer
// than MaxRecording.
func (r Recording) Validate() error {
	return r.Audio.check("audio", MaxRecording)
}

// Speech turns speech into text and text into speech with the deployment's
// speech endpoint, any API that serves OpenAI's audio routes or xAI's, found
// by its base URL; internal/out/speech implements it. It hides the
// provider's routes, models, voice and file formats. Both methods fail with
// an error wrapping ErrUnavailable when the endpoint cannot be reached, is
// overloaded or limits the rate, so a later try may succeed; with the cause
// of ctx when ctx ends; and with an internal error otherwise.
type Speech interface {
	// Transcribe returns the words spoken in audio, empty when it holds
	// none.
	Transcribe(ctx context.Context, audio Audio) (string, error)

	// Speak returns a sequence that, ranged over once, sends text and
	// yields its speech as it arrives, each chunk whole samples. Breaking
	// out of the loop cancels the request. A failure is the last value
	// yielded, and the audio yielded before it is what was spoken.
	Speak(ctx context.Context, text string) iter.Seq2[Audio, error]
}

// Playback is how much of one spoken reply there was and how much of it
// the server sent a client: what a client's report of how much it played is
// checked against. The zero Playback is a reply with no audio.
type Playback struct {
	spoken, sent time.Duration
}

// ErrPlaybackLength refuses a Playback whose durations are negative or
// whose sent audio exceeds the spoken: the server sends only audio it has.
var ErrPlaybackLength = errors.New("a playback's sent audio must be between none and all of what was spoken")

// NewPlayback returns the playback of a reply whose audio lasts spoken, of
// which sent went to the client.
func NewPlayback(spoken, sent time.Duration) (Playback, error) {
	if sent < 0 || sent > spoken {
		return Playback{}, ErrPlaybackLength
	}

	return Playback{spoken: spoken, sent: sent}, nil
}

// Heard returns how much of the reply the person heard when the client
// reports it played played: the lesser of played and the audio sent, never
// less than none, since a client cannot have played audio it was never
// sent.
func (p Playback) Heard(played time.Duration) time.Duration {
	return max(min(played, p.sent), 0)
}

// HeardText returns the part of text, the words of the whole reply, that
// the person heard when the client reports it played played, and whether
// the rest was cut. Hearing all of the audio keeps the whole text. Hearing
// less keeps the share of its runes that the heard share of the audio
// covers, cut back to the last whitespace in that share when it ends inside
// a word, so no word is half kept; a share without whitespace, as in a
// language written without spaces, is kept as it is. Trailing whitespace is
// dropped. A reply with no audio was not heard.
func (p Playback) HeardText(text string, played time.Duration) (heard string, cut bool) {
	heardFor := p.Heard(played)

	switch {
	case p.spoken == 0:
		return "", text != ""
	case heardFor == p.spoken:
		return text, false
	}

	runes := []rune(text)
	keep := new(big.Int).Mul(big.NewInt(int64(len(runes))), big.NewInt(int64(heardFor)))
	keep.Quo(keep, big.NewInt(int64(p.spoken)))

	share := runes[:keep.Int64()]
	if len(share) < len(runes) && !unicode.IsSpace(runes[len(share)]) {
		if last := lastSpace(share); last >= 0 {
			share = share[:last]
		}
	}

	return strings.TrimRightFunc(string(share), unicode.IsSpace), true
}

func lastSpace(runes []rune) int {
	for i, r := range slices.Backward(runes) {
		if unicode.IsSpace(r) {
			return i
		}
	}

	return -1
}
