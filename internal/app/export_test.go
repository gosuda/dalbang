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

// allTools returns every tool the app can offer a task, by name.
func allTools() map[port.ToolName]tool {
	tools := map[port.ToolName]tool{}
	for _, t := range []tool{computerTool, shellTool, readFilesTool, writeFileTool, browserTool, fetchTool, vaultItemsTool, fillFormTool, secureFormTool} {
		tools[t.info().spec.Name] = t
	}

	for _, m := range mediaTools {
		tools[m.tool.info().spec.Name] = m.tool
	}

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
