package app

import (
	"sync"
	"testing"
	"testing/synctest"

	"gosuda.org/dalbang/internal/fake/speech"
	"gosuda.org/dalbang/internal/port"
)

// A barge-in on a reply whose reply_end went out, before the conversation
// heard that its speaking ended, stops the reply with no silence: a reply
// whose reply_end came gets none (docs/api.md, Server frames). The client
// may still be playing what it holds of the reply when the person speaks
// over it, while the conversation is busy with the person's last
// utterance.
func TestSpeaker_noSilenceAfterReplyEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var (
			mu  sync.Mutex
			got []port.VoiceOutput
		)

		c := &conversation{a: &agent{speech: &speech.Speech{}}, out: func(out port.VoiceOutput) error {
			mu.Lock()
			defer mu.Unlock()

			got = append(got, out)

			return nil
		}}
		sp := &speaker{c: c, done: make(chan spokeReply), queue: []string{"Booked."}}
		defer sp.stop()

		if err := sp.next(t.Context()); err != nil {
			t.Fatal(err)
		}

		// The reply's goroutine has sent reply_end and waits to tell the
		// conversation, which has not read it yet.
		synctest.Wait()

		if err := sp.silence(sp.current.id); err != nil {
			t.Fatal(err)
		}

		mu.Lock()
		defer mu.Unlock()

		ended := false
		for _, out := range got {
			switch out.(type) {
			case port.VoiceReplyEnd:
				ended = true
			case port.VoiceSilence:
				if ended {
					t.Errorf("outputs %+v: a silence after the reply's reply_end", got)
				}
			}
		}

		if !ended {
			t.Fatalf("outputs %+v, want the reply ended before the barge-in", got)
		}
	})
}
