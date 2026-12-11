// Package speech is an in-process port.Speech for tests. Its speech is the
// text itself: Speak yields the UTF-8 bytes of what it is given as the
// audio, and Transcribe reads the words back out of audio, so Say makes
// audio that transcribes to given words, and a test finds what was spoken
// in the audio a client got.
package speech

import (
	"bytes"
	"context"
	"iter"
	"slices"
	"sync"

	"gosuda.org/dalbang/internal/port"
)

// chunkBytes is the most audio one value Speak yields holds: 20 ms, so a
// sentence arrives in several pieces as a provider's stream does.
const chunkBytes = port.AudioSampleRate * 2 / 50

// Speech keeps every text it was asked to speak and every audio it was
// asked to transcribe, so a test can scan what went to the endpoint.
type Speech struct {
	mu sync.Mutex
	// +checklocks:mu
	spoken []string
	// +checklocks:mu
	heard []port.Audio
	// +checklocks:mu
	err error
	// +checklocks:mu
	gate chan struct{}
	// +checklocks:mu
	transcribeGate chan struct{}
	// +checklocks:mu
	unvoiced string
}

var _ port.Speech = (*Speech)(nil)

// Say returns audio that transcribes to text: its bytes, with a zero byte
// to make whole samples.
func Say(text string) port.Audio {
	a := port.Audio(text)
	if len(a)%2 != 0 {
		a = append(a, 0)
	}

	return a
}

// Words returns the words audio made by Say holds, of one text or of
// several played one after another.
func Words(a port.Audio) string {
	return string(bytes.ReplaceAll(a, []byte{0}, nil))
}

// Fail makes every later call fail with err.
func (s *Speech) Fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.err = err
}

// Gate makes every later Speak wait for a value from the channel it returns
// before it yields audio, so a test decides when each text is synthesized.
func (s *Speech) Gate() chan<- struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.gate = make(chan struct{})

	return s.gate
}

// GateTranscribe makes every later Transcribe wait for a value from the
// channel it returns before it answers, so a test decides when the words of
// each audio are heard.
func (s *Speech) GateTranscribe() chan<- struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.transcribeGate = make(chan struct{})

	return s.transcribeGate
}

// Unvoiced makes every later Speak of text yield no audio, as an endpoint
// that answers a text it cannot voice with an empty body.
func (s *Speech) Unvoiced(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.unvoiced = text
}

// Spoken returns every text Speak was given, in order.
func (s *Speech) Spoken() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.spoken)
}

// Heard returns every audio Transcribe was given, in order.
func (s *Speech) Heard() []port.Audio {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.heard)
}

func (s *Speech) Transcribe(ctx context.Context, audio port.Audio) (string, error) {
	s.mu.Lock()
	s.heard = append(s.heard, slices.Clone(audio))
	err, gate := s.err, s.transcribeGate
	s.mu.Unlock()

	if err != nil {
		return "", err
	}

	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
		}
	}

	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}

	return Words(audio), nil
}

func (s *Speech) Speak(ctx context.Context, text string) iter.Seq2[port.Audio, error] {
	return func(yield func(port.Audio, error) bool) {
		s.mu.Lock()
		s.spoken = append(s.spoken, text)
		err, gate, empty := s.err, s.gate, text == s.unvoiced
		s.mu.Unlock()

		if err != nil {
			yield(nil, err)

			return
		}

		if empty {
			return
		}

		if gate != nil {
			select {
			case <-gate:
			case <-ctx.Done():
				yield(nil, context.Cause(ctx))

				return
			}
		}

		for chunk := range slices.Chunk(Say(text), chunkBytes) {
			if ctx.Err() != nil {
				yield(nil, context.Cause(ctx))

				return
			}

			if !yield(slices.Clone(chunk), nil) {
				return
			}
		}
	}
}
