// Package model is a scripted port.Model for tests. Each request takes the
// next answer of the script, and the model keeps every request it got, so a
// test can check what the agent loop sent and when.
package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"slices"
	"sync"

	"gosuda.org/dalbang/internal/port"
)

// Answer is what one request gets: Events yielded in order, then Err when it
// is set. Hold makes the request wait until its ctx ends, as a model that
// takes long to answer, and yield the cause of ctx. Wait, when set, holds
// the answer until it is closed, so a test decides when the answer comes.
type Answer struct {
	Events []port.ModelEvent
	Err    error
	Hold   bool
	Wait   <-chan struct{}
}

// Model answers from a script. Its models are the ones New was given, all
// with the same capabilities.
type Model struct {
	offered []port.ModelRef
	caps    port.ModelCapabilities

	mu sync.Mutex
	// +checklocks:mu
	script []Answer
	// +checklocks:mu
	requests []port.ModelRequest
	// +checklocks:mu
	asked chan struct{}
}

var _ port.Model = (*Model)(nil)

// New returns a Model that offers models, each with caps, and an empty
// script.
func New(caps port.ModelCapabilities, models ...port.ModelRef) *Model {
	return &Model{offered: models, caps: caps, asked: make(chan struct{})}
}

// Script adds answers to the end of the script.
func (m *Model) Script(answers ...Answer) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.script = append(m.script, answers...)
}

// Requests returns every request the model got, in order.
func (m *Model) Requests() []port.ModelRequest {
	m.mu.Lock()
	defer m.mu.Unlock()

	return slices.Clone(m.requests)
}

// Asked returns a channel that is closed at the next request.
func (m *Model) Asked() <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.asked
}

func (m *Model) Offered() []port.ModelRef { return slices.Clone(m.offered) }

func (m *Model) Capabilities(model port.ModelRef) (port.ModelCapabilities, error) {
	if !slices.Contains(m.offered, model) {
		return port.ModelCapabilities{}, fmt.Errorf("fake model %v: %w", model, port.ErrNotFound)
	}

	return m.caps, nil
}

// Generate answers with the next answer of the script; a request past the
// end of the script fails with an internal error.
func (m *Model) Generate(ctx context.Context, req port.ModelRequest) iter.Seq2[port.ModelEvent, error] {
	return func(yield func(port.ModelEvent, error) bool) {
		a, ok := m.next(req)
		if !ok {
			yield(nil, errors.New("fake model: the script has no more answers"))

			return
		}

		if a.Hold {
			<-ctx.Done()
			yield(nil, context.Cause(ctx))

			return
		}

		if a.Wait != nil {
			select {
			case <-a.Wait:
			case <-ctx.Done():
				yield(nil, context.Cause(ctx))

				return
			}
		}

		for _, e := range a.Events {
			if !yield(e, nil) {
				return
			}
		}

		if a.Err != nil {
			yield(nil, a.Err)
		}
	}
}

func (m *Model) next(req port.ModelRequest) (Answer, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.requests = append(m.requests, req)
	close(m.asked)
	m.asked = make(chan struct{})

	if len(m.script) == 0 {
		return Answer{}, false
	}

	a := m.script[0]
	m.script = m.script[1:]

	return a, true
}

// Usage is the token count every answer below reports.
var Usage = port.TokenUsage{Input: 100, Output: 10}

// Text is an answer that says text and ends the turn.
func Text(text string) Answer {
	return Answer{Events: []port.ModelEvent{
		port.TextDelta{Text: text},
		port.TextPart{Text: text},
		Usage,
		port.StopEndTurn,
	}}
}

// Calls is an answer that calls tools and waits for their results.
func Calls(calls ...port.ToolCall) Answer {
	events := make([]port.ModelEvent, 0, len(calls)+2)
	for _, c := range calls {
		events = append(events, port.ToolCallPart{Call: c})
	}

	return Answer{Events: append(events, Usage, port.StopToolUse)}
}

// Call returns a call of tool with args, which it encodes as JSON.
func Call(id port.ToolCallID, tool port.ToolName, args any) port.ToolCall {
	raw, err := json.Marshal(args)
	if err != nil {
		panic(fmt.Sprintf("fake model: encode the arguments of %s: %v", tool, err))
	}

	return port.ToolCall{ID: id, Name: tool, Args: raw}
}

// Unavailable is an answer from a provider that cannot be reached.
func Unavailable() Answer {
	return Answer{Err: fmt.Errorf("fake model: %w", port.ErrUnavailable)}
}

// Hold is an answer that never comes, until the request's ctx ends.
func Hold() Answer {
	return Answer{Hold: true}
}
