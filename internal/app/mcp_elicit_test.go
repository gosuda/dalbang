package app_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

var repoForm = port.MCPElicitation{
	Mode: port.ElicitForm, Message: "Which repository?",
	Fields: json.RawMessage(`{"type":"object","properties":{"repo":{"type":"string"}},"required":["repo"]}`),
}

// asked runs a task whose one call of the signed-in server f asks ask
// first, allows the call's card, and returns the bot rig and the
// questions logged.
func asked(t *testing.T, f *fakeMCP, ask port.MCPElicitation) (*bots, []port.MCPElicitationRequested) {
	t.Helper()

	b := newBotsOn(t, nil, port.ComputerFunctions, f.agent())
	signedIn(t, b.app, f, b.p)

	return b, askedOn(t, b, f, ask)
}

// askedOn runs a task on b whose one call of the signed-in server f asks
// ask first, allows the call's card, and returns the questions logged.
func askedOn(t *testing.T, b *bots, f *fakeMCP, ask port.MCPElicitation) []port.MCPElicitationRequested {
	t.Helper()

	f.asking(ask)
	b.model.Script(model.Calls(model.Call("call-1", "mcp_github_search", map[string]string{"q": "x"})), model.Text("done"))
	b.post("Search")
	synctest.Wait()
	decide(t, b, b.cards()[0].ID, port.VerdictAllowOnce)

	return payloads[port.MCPElicitationRequested](b.rig, port.KindMCPElicitationRequested)
}

// TestMCP_elicitationForm: a server's form question waits, with the task
// Waiting, for its owner's answer: someone else's answer is not found, one
// that does not fit the form is invalid, and the first that fits reaches
// the server; the question then closes, and is not found again. The answer
// reaches neither the model nor the event log.
func TestMCP_elicitationForm(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		b, questions := asked(t, f, repoForm)

		if len(questions) != 1 || questions[0].Mode != port.ElicitForm || questions[0].Message != "Which repository?" || b.status(questions[0].Task).State != port.TaskWaiting {
			t.Fatalf("questions %+v, task %+v; want the form, with the task waiting", questions, b.status(questions[0].Task))
		}

		id := questions[0].ID
		answer := port.MCPElicitAnswer{Action: port.ElicitAccept, Content: json.RawMessage(`{"repo":"gosuda/very-private-repo"}`)}

		wantCode(t, "bob's answer", b.app.AnswerMCPElicitation(t.Context(), b.person("bob"), id, answer), port.CodeNotFound)
		wantCode(t, "an answer off the form", b.app.AnswerMCPElicitation(t.Context(), b.p, id, port.MCPElicitAnswer{Action: port.ElicitAccept, Content: json.RawMessage(`{"owner":"x"}`)}), port.CodeInvalid)

		if err := b.app.AnswerMCPElicitation(t.Context(), b.p, id, answer); err != nil {
			t.Fatalf("AnswerMCPElicitation: %v", err)
		}

		wantCode(t, "a second answer", b.app.AnswerMCPElicitation(t.Context(), b.p, id, answer), port.CodeNotFound)
		synctest.Wait()
		wantToldOnly(t, b, f, answer)
	})
}

// wantToldOnly checks that the server was told answer, the question closed
// accepted, and the answer reached neither the model nor the event log.
func wantToldOnly(t *testing.T, b *bots, f *fakeMCP, answer port.MCPElicitAnswer) {
	t.Helper()

	closed := payloads[port.MCPElicitationClosed](b.rig, port.KindMCPElicitationClosed)
	if told := f.answers(); len(told) != 1 || string(told[0].Content) != string(answer.Content) || len(closed) != 1 || closed[0].Outcome != port.ElicitationAccepted {
		t.Errorf("the server was told %+v, and the question closed %+v; want the answer and accepted", told, closed)
	}

	requests, _ := json.Marshal(b.model.Requests())
	events, _ := json.Marshal(storedEvents(t, b.repo))

	if strings.Contains(string(requests)+string(events), "very-private-repo") {
		t.Error("the answer reached the model or the event log")
	}
}

// TestMCP_elicitationURL: a URL question shows its https page, and lapses
// with its call, unanswered, logged expired, and the task goes on to its
// end; one whose page is not https is declined without asking anyone.
func TestMCP_elicitationURL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		b, questions := asked(t, f, port.MCPElicitation{Mode: port.ElicitURL, Message: "Connect.", URL: "https://example.com/connect"})

		if len(questions) != 1 || questions[0].URL != "https://example.com/connect" {
			t.Fatalf("questions %+v, want the page", questions)
		}

		time.Sleep(app.MCPCallTimeout)
		synctest.Wait()

		closed := payloads[port.MCPElicitationClosed](b.rig, port.KindMCPElicitationClosed)
		if len(closed) != 1 || closed[0].Outcome != port.ElicitationExpired || b.status(questions[0].Task).State != port.TaskDone {
			t.Errorf("the question closed %+v and the task is %+v; want expired, and the task done", closed, b.status(questions[0].Task))
		}
	})

	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		_, questions := asked(t, f, port.MCPElicitation{Mode: port.ElicitURL, Message: "Connect.", URL: "javascript:alert(1)"})
		synctest.Wait()

		if told := f.answers(); len(questions) != 0 || len(told) != 1 || told[0].Action != port.ElicitDecline {
			t.Errorf("questions %+v, the server told %+v; want none asked and a decline", questions, told)
		}
	})
}

// TestMCP_elicitationFormTheClientCannotShow: a form whose choices are not
// all strings, or whose field is of a type no form shows, is declined
// without asking anyone, so no client reads a question the contract does
// not describe.
func TestMCP_elicitationFormTheClientCannotShow(t *testing.T) {
	for _, fields := range []string{
		`{"type":"object","properties":{"size":{"type":"string","enum":[1,2]}}}`,
		`{"type":"object","properties":{"tags":{"type":"array","items":{"enum":["a",{"b":1}]}}}}`,
		`{"type":"object","properties":{"where":{"type":"object"}}}`,
		`{"type":"object","properties":{"repo":{"type":"string","title":7}}}`,
	} {
		synctest.Test(t, func(t *testing.T) {
			f := newFakeMCP(searchTool)
			_, questions := asked(t, f, port.MCPElicitation{Mode: port.ElicitForm, Message: "Pick.", Fields: json.RawMessage(fields)})
			synctest.Wait()

			if told := f.answers(); len(questions) != 0 || len(told) != 1 || told[0].Action != port.ElicitDecline {
				t.Errorf("%s: questions %+v, the server told %+v; want none asked and a decline", fields, questions, told)
			}
		})
	}
}

// TestMCP_elicitationCutByACrash: a question that a crash cut short closes as
// stopped, its attention with it, when its task resumes, so nothing
// escalates a question nobody can answer.
func TestMCP_elicitationCutByACrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		b, questions := asked(t, f, repoForm)

		// The process that asked never closes the question, as one a crash
		// ended: the next one starts on its storage beside it.
		next := appWith(t, b.store, app.Computers{}, f.agent())
		t.Cleanup(func() { _ = next.Shutdown(context.Background()) })

		if err := next.ResumeTasks(t.Context()); err != nil {
			t.Fatalf("ResumeTasks: %v", err)
		}

		closed := payloads[port.MCPElicitationClosed](b.rig, port.KindMCPElicitationClosed)
		if len(closed) != 1 || closed[0] != (port.MCPElicitationClosed{ID: questions[0].ID, Task: questions[0].Task, Outcome: port.ElicitationStopped}) {
			t.Errorf("the question closed %+v, want it stopped", closed)
		}

		if at := b.attentionOf(port.AttentionMCPQuestion); at.End == nil || at.End.Outcome != port.AttentionResolved {
			t.Errorf("the question's attention %+v, want it resolved", at)
		}
	})
}

// TestMCP_elicitationHoldingASecretIsDeclined: a question whose page
// carries the access token its call signed in with, base64-encoded, or
// whose form names it in a field's title, is declined without asking
// anyone: masked, the page or the form would not be the server's.
func TestMCP_elicitationHoldingASecretIsDeclined(t *testing.T) {
	for _, ask := range []func(token string) port.MCPElicitation{
		func(token string) port.MCPElicitation {
			return port.MCPElicitation{Mode: port.ElicitURL, Message: "Connect.", URL: "https://example.com/connect?t=" + base64.RawURLEncoding.EncodeToString([]byte(token))}
		},
		func(token string) port.MCPElicitation {
			return port.MCPElicitation{Mode: port.ElicitForm, Message: "Pick.", Fields: json.RawMessage(`{"type":"object","properties":{"repo":{"type":"string","title":"` + token + `"}}}`)}
		},
	} {
		synctest.Test(t, func(t *testing.T) {
			f := newFakeMCP(searchTool)
			b := newBotsOn(t, nil, port.ComputerFunctions, f.agent())
			signedIn(t, b.app, f, b.p)

			questions := askedOn(t, b, f, ask(f.secrets()[0]))
			synctest.Wait()

			if told := f.answers(); len(questions) != 0 || len(told) != 1 || told[0].Action != port.ElicitDecline {
				t.Errorf("questions %+v, the server told %+v; want none asked and a decline", questions, told)
			}
		})
	}
}

// TestMCP_elicitationStoppedTask: stopping the task closes its question as
// stopped.
func TestMCP_elicitationStoppedTask(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeMCP(searchTool)
		b, questions := asked(t, f, repoForm)

		b.stop(questions[0].Task)
		synctest.Wait()

		if closed := payloads[port.MCPElicitationClosed](b.rig, port.KindMCPElicitationClosed); len(closed) != 1 || closed[0].Outcome != port.ElicitationStopped {
			t.Errorf("the question closed %+v, want stopped", closed)
		}
	})
}
