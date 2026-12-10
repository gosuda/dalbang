package app

import (
	"context"
	"encoding/json"
	"sync/atomic"

	"gosuda.org/dalbang/internal/app/approval"
	"gosuda.org/dalbang/internal/port"
)

// sendArgs are the arguments of the gated tool AddGatedTool adds.
type sendArgs struct {
	To string `json:"to"`
}

func (sendArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"to":{"type":"string"}},"required":["to"],"additionalProperties":false}`)
}

func (a sendArgs) Validate() error {
	if a.To == "" {
		return &port.InvalidError{Field: "to", Reason: "must not be empty"}
	}

	return nil
}

// AddGatedTool gives a's tasks a gated tool named send, as the tools of
// later waves will be, and returns the count of its calls that ran.
func AddGatedTool(a *App) *atomic.Int32 {
	var ran atomic.Int32

	send := typedTool[sendArgs]{
		Name:        "send",
		Description: "Send a message for the person.",
		Effect:      port.EffectGated,
		run: func(context.Context, *taskEnv, sendArgs) (toolResult, error) {
			ran.Add(1)

			return textResult("sent"), nil
		},
		describe: func(a sendArgs) (string, string) { return "Send a message", a.To },
	}

	a.agent.mu.Lock()
	a.agent.extra = append(a.agent.extra, send)
	a.agent.mu.Unlock()

	return &ran
}

// probeArgs are the arguments of the tool AddProbeTool adds.
type probeArgs struct {
	URL string `json:"url"`
}

func (probeArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"url":{"type":"string"}},"required":["url"],"additionalProperties":false}`)
}

func (probeArgs) Validate() error { return nil }

// AddProbeTool gives a's tasks a tool named probe of effect, whose calls
// act on the domain of their url, and returns the count of its calls that
// ran.
func AddProbeTool(a *App, effect port.EffectClass) *atomic.Int32 {
	var ran atomic.Int32

	probe := typedTool[probeArgs]{
		Name:        "probe",
		Description: "Probe a page.",
		Effect:      effect,
		run: func(context.Context, *taskEnv, probeArgs) (toolResult, error) {
			ran.Add(1)

			return textResult("probed"), nil
		},
		describe: func(a probeArgs) (string, string) { return "Probe a page", a.URL },
		targets:  port.TargetDomain,
		target:   func(a probeArgs) string { return a.URL },
	}

	a.agent.mu.Lock()
	a.agent.extra = append(a.agent.extra, probe)
	a.agent.mu.Unlock()

	return &ran
}

// PostBackground posts text to p's bot as background work, such as a
// routine, will: a task it starts is a background task.
func PostBackground(a *App, p port.Principal, bot port.BotID, text string) (port.TaskID, error) {
	return a.agent.send(context.Background(), p, post{bot: bot, text: text, actor: sessionStream(p.SessionID), origin: port.OriginBackground})
}

// GatedCallRuns reports whether a gated call frozen as digest runs once its
// card, as storage keeps it, reads rec.
func GatedCallRuns(rec port.ApprovalRecord, digest port.CallDigest) bool {
	g, _ := approval.FromDecision(rec, digest)
	ran := false
	p := prepared{
		effect: port.EffectGated,
		digest: digest,
		run: func(context.Context, *taskEnv, granted) (toolResult, error) {
			ran = true

			return toolResult{}, nil
		},
	}

	_, err := p.execute(context.Background(), nil, g)

	return ran && err == nil
}

// MaxPageText is the most of a page's text the browser and fetch tools show.
const MaxPageText = maxPageText

// FileStderrBytes is the most of a file command's stderr that a file tool's
// error quotes.
const FileStderrBytes = stderrBytes

// ChangedWhere is how a late computer call tells the screen changed.
var ChangedWhere = changedWhere

// FileDiff is the diff a write's card shows.
var FileDiff = fileDiff

// ReviewInstructions is Auto Review's fixed prompt, by which a test model
// tells a review from a turn.
const ReviewInstructions = reviewInstructions

// allTools returns every tool the app can offer a task, by name.
func allTools() map[port.ToolName]tool {
	tools := map[port.ToolName]tool{}
	for _, t := range []tool{computerTool, shellTool, readFilesTool, writeFileTool, browserTool, fetchTool, vaultItemsTool, fillFormTool, secureFormTool, listSkillsTool, loadSkillTool, publishPageTool} {
		tools[t.info().spec.Name] = t
	}

	for _, m := range mediaTools {
		tools[m.tool.info().spec.Name] = m.tool
	}

	for _, t := range memoryTools {
		tools[t.info().spec.Name] = t
	}

	for _, t := range meetingTools {
		tools[t.info().spec.Name] = t
	}

	mail := port.ChannelMessage{ReplyTo: port.ChannelAddress{Conversation: "carol@example.com"}}
	tools[port.ReplyMessageTool] = replyMessageTool(mail, port.ChannelMailbox)
	tools[port.ConfirmPostTool] = confirmPostTool(port.ChannelMessage{})

	return tools
}

// ToolTargets returns the kind of target the calls of the tool named name
// carry, and whether the app offers such a tool.
func ToolTargets(name port.ToolName) (port.TargetKind, bool) {
	t, ok := allTools()[name]
	if !ok {
		return "", false
	}

	return t.info().targets, true
}

// ScopeOf decodes args for the tool named name and returns what rules know
// of the call.
func ScopeOf(name port.ToolName, args string) (port.CallScope, error) {
	p, err := allTools()[name].prepare(json.RawMessage(args))

	return p.scope, err
}

// VoiceIntentInstructions are what a pipeline conversation's intent call
// reads, by which a test model tells it from a turn.
const VoiceIntentInstructions = voiceIntentInstructions

// PKCEChallenge is the S256 code challenge an X link sends.
var PKCEChallenge = pkceChallenge

// RootShellScope decodes args for the shell tool a team that allows root
// commands gets, and returns what rules know of the call.
func RootShellScope(args string) (port.CallScope, error) {
	p, err := rootShellTool.prepare(json.RawMessage(args))

	return p.scope, err
}

// MCPCallTimeout bounds one MCP tool call, the person's answers included.
const MCPCallTimeout = mcpCallTimeout

// HoldExitingRunner stands in for a runner of bot that is exiting: until
// release, it is the bot's runner and has not exited. release then exits
// it as a runner's exit does, which dispatches the bot's waiting messages.
func HoldExitingRunner(a *App, bot port.BotID) (release func(context.Context)) {
	r := &runner{a: a.agent, bot: bot, done: make(chan struct{})}

	a.agent.mu.Lock()
	a.agent.runners[bot] = r
	a.agent.mu.Unlock()

	return func(ctx context.Context) {
		a.agent.mu.Lock()
		delete(a.agent.runners, bot)
		a.agent.mu.Unlock()

		close(r.done)
		a.agent.redispatch(ctx, bot)
	}
}
