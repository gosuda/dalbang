package http_test

import (
	"context"
	"slices"
	"sync"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// fakeVoice is a port.Voice whose answers each test sets. Every use case
// records its call; Converse sends outputs, then keeps what recv returns,
// once hold is closed if it is set, until recv fails or converseEnd gives
// it an error to return.
type fakeVoice struct {
	text string
	memo port.VoiceMemo
	// err fails every use case.
	err error
	// transcribing is how long Dictate and PostVoiceMemo take, as a
	// transcription on a local CPU can.
	transcribing time.Duration

	outputs     []port.VoiceOutput
	converseEnd chan error
	// hold, while open, keeps Converse busy, as a transcription can.
	hold chan struct{}

	mu sync.Mutex
	// +checklocks:mu
	calls []any
	// +checklocks:mu
	inputs []port.VoiceInput
}

type (
	dictateCall struct {
		p   port.Principal
		rec port.Recording
	}
	voiceMemoCall struct {
		p   port.Principal
		bot port.BotID
		rec port.Recording
	}
	converseCall struct {
		p     port.Principal
		setup port.VoiceSetup
	}
)

func newFakeVoice() *fakeVoice {
	return &fakeVoice{
		text:        "책상 위의 서류를 정리해 줘",
		memo:        port.VoiceMemo{Task: "task-1", Text: "Water the plants"},
		converseEnd: make(chan error, 1),
	}
}

func (f *fakeVoice) record(call any) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, call)
}

func (f *fakeVoice) recorded() []any {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.calls)
}

func (f *fakeVoice) received() []port.VoiceInput {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.inputs)
}

func (f *fakeVoice) Dictate(_ context.Context, p port.Principal, rec port.Recording) (string, error) {
	f.record(dictateCall{p: p, rec: rec})
	time.Sleep(f.transcribing)

	return f.text, f.err
}

func (f *fakeVoice) PostVoiceMemo(_ context.Context, p port.Principal, bot port.BotID, rec port.Recording) (port.VoiceMemo, error) {
	f.record(voiceMemoCall{p: p, bot: bot, rec: rec})
	time.Sleep(f.transcribing)

	return f.memo, f.err
}

func (f *fakeVoice) Converse(ctx context.Context, p port.Principal, setup port.VoiceSetup, client port.VoiceClient) error {
	f.record(converseCall{p: p, setup: setup})

	if f.err != nil {
		return f.err
	}

	for _, out := range f.outputs {
		if err := client.Send(out); err != nil {
			return err
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	failed := make(chan error, 1)

	var reading sync.WaitGroup
	defer reading.Wait()
	defer cancel()

	reading.Go(func() { failed <- f.keep(ctx, client) })

	select {
	case err := <-failed:
		return err
	case err := <-f.converseEnd:
		return err
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// keep keeps what the client sends until Recv fails, and returns why.
func (f *fakeVoice) keep(ctx context.Context, client port.VoiceClient) error {
	if f.hold != nil {
		select {
		case <-f.hold:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}

	for {
		in, err := client.Recv(ctx)
		if err != nil {
			return err
		}

		f.mu.Lock()
		f.inputs = append(f.inputs, in)
		f.mu.Unlock()
	}
}
