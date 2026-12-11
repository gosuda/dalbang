package app

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"gosuda.org/dalbang/internal/app/approval"
	"gosuda.org/dalbang/internal/port"
)

// taintReason is the card's taint for a turn that read outside content.
const taintReason = "this turn read outside content, such as a page, a file or a search result"

var (
	// errNoGrant refuses a call that holds no grant for its digest.
	errNoGrant = errors.New("a call runs only with a grant for its exact arguments")
	// errNotGranted marks a call that the decision table or its card did
	// not allow.
	errNotGranted = errors.New("the call did not run")
	// errReviewDenied is what the model learns of a call Auto Review
	// denied. Auto Review's reason stays out of the transcript: a tainted
	// turn may have written it.
	errReviewDenied = fmt.Errorf("%w: Auto Review judged it must not run", errNotGranted)
)

// tool is a port.Tool[A] with what runs it, for the loop to hold tools of
// every argument type together.
type tool interface {
	info() toolInfo
	// prepare decodes a call's arguments into a call ready to run, or fails
	// with an *InvalidError the model gets back.
	prepare(args json.RawMessage) (prepared, error)
}

type toolInfo struct {
	spec      port.ToolSpec
	effect    port.EffectClass
	untrusted bool
	// outside marks a tool whose spec itself is outside content, such as
	// what an MCP server says of its tool: a turn that offers it reads it
	// (Invariant 5).
	outside bool
	// targets is the kind of target the tool's calls act on, empty for a
	// tool whose calls name none.
	targets port.TargetKind
}

// prepared is a decoded call: what runs it, what its card says, its
// effect, and what rules know of it. call sets its digest, which freezes it.
type prepared struct {
	run            func(ctx context.Context, env *taskEnv, g granted) (toolResult, error)
	action, target string
	// cardTarget, when set, says on a card where the call acts with what
	// only the computer knows, in place of target.
	cardTarget func(ctx context.Context, env *taskEnv) (string, error)
	// targetNow, when set, writes target from what storage holds now, for
	// Auto Review and the card alike, or fails the call before either.
	targetNow func(ctx context.Context, env *taskEnv) (string, error)
	// resolve, set for a call whose target only the computer knows, returns
	// the call as it acts on that target: the path the guest resolves its
	// path to, or the page the browser's tab in front shows. Until then the
	// call's scope has a target with no value, which is not canonical, so a
	// call that is never resolved asks first.
	resolve      func(ctx context.Context, env *taskEnv) (prepared, error)
	vaultItem    port.VaultItemName
	effect       port.EffectClass
	writesMemory bool
	scope        port.CallScope
	digest       port.CallDigest
}

// granted is what a frozen call runs with: the grant that let it run and the
// digest that froze it. A tool that uses vault values checks it covers the
// call before it opens any; such a call is gated, so its grant is a person's
// allow.
type granted struct {
	grant  approval.Grant
	digest port.CallDigest
}

func (g granted) covers() bool { return g.grant.Covers(g.digest) }

// toolResult is what a call returns to the model: text and images, and
// their size in bytes.
type toolResult struct {
	parts []port.Part
	bytes int64
	// failed marks a call that ran in part and failed, whose parts say how.
	failed bool
}

func (t toolResult) status() port.ToolCallStatus {
	if t.failed {
		return port.CallFailed
	}

	return port.CallSucceeded
}

func textResult(text string) toolResult {
	return toolResult{parts: []port.Part{port.TextPart{Text: text}}, bytes: int64(len(text))}
}

// typedTool runs a port.Tool[A] with run, or with runGranted when its calls
// need the grant they run with: to open vault values, or to check the
// screen a person's allow was given for. describe says what a
// call does and where, for its card; a tool without one is described by its
// name. targetNow, when set, writes the target of a call that changes what
// storage holds from what it holds now, such as the memory entry a call
// replaces. target returns the raw text of what a call acts on, a path or a URL
// as targets says, for rules; a tool without one acts on nothing a rule
// names. cardTarget, when set, writes a card's target from the computer, as
// the diff of a file a call writes. effect, when set, classes one call by
// its arguments in place of the tool's Effect, as what the call can reach
// decides. vaultItem makes a call that names the vault item it uses gated
// whatever its effect. resolve, for a tool whose target only the computer
// knows, returns args acting on the target the computer resolves theirs to,
// false when it cannot resolve it, or an *InvalidError for a target the tool
// refuses once resolved.
type typedTool[A port.ToolArgs] struct {
	port.Tool[A]
	run        func(ctx context.Context, env *taskEnv, args A) (toolResult, error)
	runGranted func(ctx context.Context, env *taskEnv, args A, g granted) (toolResult, error)
	describe   func(args A) (action, target string)
	cardTarget func(ctx context.Context, env *taskEnv, args A) (string, error)
	targetNow  func(ctx context.Context, env *taskEnv, args A) (string, error)
	targets    port.TargetKind
	target     func(args A) string
	effect     func(args A) port.EffectClass
	vaultItem  func(args A) port.VaultItemName
	resolve    func(ctx context.Context, env *taskEnv, args A) (A, bool, error)
	// writesMemory marks a tool whose calls change the bot's memory.
	writesMemory bool
}

func (t typedTool[A]) info() toolInfo {
	return toolInfo{spec: t.Spec(), effect: t.Effect, untrusted: t.Untrusted, targets: t.targets}
}

func (t typedTool[A]) prepare(raw json.RawMessage) (prepared, error) {
	args, err := t.Decode(raw)
	if err != nil {
		return prepared{}, err
	}

	p := t.prepared(args)
	if t.resolve != nil {
		p.scope.Target = port.CallTarget{Kind: t.targets}
		p.resolve = func(ctx context.Context, env *taskEnv) (prepared, error) {
			resolved, ok, err := t.resolve(ctx, env, args)
			if err != nil || !ok {
				return p, err
			}

			return t.prepared(resolved), nil
		}
	}

	return p, nil
}

// prepared returns the call args make.
func (t typedTool[A]) prepared(args A) prepared {
	p := prepared{
		run:          func(ctx context.Context, env *taskEnv, _ granted) (toolResult, error) { return t.run(ctx, env, args) },
		action:       fmt.Sprintf("Use the %s tool", t.Name),
		effect:       t.Effect,
		writesMemory: t.writesMemory,
	}
	if t.runGranted != nil {
		p.run = func(ctx context.Context, env *taskEnv, g granted) (toolResult, error) {
			return t.runGranted(ctx, env, args, g)
		}
	}
	if t.effect != nil {
		p.effect = t.effect(args)
	}
	if t.vaultItem != nil {
		if p.vaultItem = t.vaultItem(args); p.vaultItem != "" {
			p.effect = port.EffectGated
		}
	}
	p.scope = port.CallScope{Tool: t.Name, Effect: p.effect}
	t.describeCall(&p, args)
	if t.target != nil {
		p.scope.Target = callTarget(t.targets, t.target(args))
	}

	return p
}

// describeCall sets what p's card says of the call args.
func (t typedTool[A]) describeCall(p *prepared, args A) {
	if t.describe != nil {
		p.action, p.target = t.describe(args)
	}

	if t.cardTarget != nil {
		p.cardTarget = func(ctx context.Context, env *taskEnv) (string, error) { return t.cardTarget(ctx, env, args) }
	}

	if t.targetNow != nil {
		p.targetNow = func(ctx context.Context, env *taskEnv) (string, error) { return t.targetNow(ctx, env, args) }
	}
}

// toolbox is the tools one task offers its model.
type toolbox struct {
	tools map[port.ToolName]tool
	order []port.ToolName
	// builtinComputer offers the computer through the provider's built-in
	// tool rather than as a function.
	builtinComputer bool
}

func (tb *toolbox) add(t tool) {
	name := t.info().spec.Name
	tb.tools[name] = t
	tb.order = append(tb.order, name)
}

// outside reports whether a tool of tb has a spec of outside content.
func (tb toolbox) outside() bool {
	for _, t := range tb.tools {
		if t.info().outside {
			return true
		}
	}

	return false
}

func (tb toolbox) specs() []port.ToolSpec {
	specs := make([]port.ToolSpec, 0, len(tb.order))
	for _, name := range tb.order {
		if name == port.ComputerToolName && tb.builtinComputer {
			continue
		}

		specs = append(specs, tb.tools[name].info().spec)
	}

	return specs
}

// toolsFor returns the tools task, of b's, on a model with caps gets:
// those whose backend the server has, the computer only for a model that
// can see the screen, the shell that runs commands as root only when
// b's owner's team allows them, the team's skills for a member of a team,
// the reply tool of a task that answers a channel message, and those of
// b's owner's MCP servers. A chat with a Team Bot only proposes to the Team
// Bot's memory, so it gets remember alone of the memory tools.
func (a *agent) toolsFor(ctx context.Context, b port.Bot, task port.TaskID, caps port.ModelCapabilities) (toolbox, error) {
	tb := toolbox{tools: map[port.ToolName]tool{}}

	if a.computers.backend() == nil {
		policy, err := a.computers.policy(ctx, b.Owner)
		if err != nil {
			return toolbox{}, err
		}

		a.addComputerTools(&tb, caps, policy.RootCommands)
	}

	a.addStaticTools(&tb, b)

	if err := a.addSkillTools(ctx, &tb, b.Owner); err != nil {
		return toolbox{}, err
	}
	tb.add(publishPageTool)
	a.mu.Lock()
	for _, t := range a.extra {
		tb.add(t)
	}
	a.mu.Unlock()

	if err := a.addChannelTools(ctx, &tb, task); err != nil {
		return toolbox{}, err
	}

	return tb, a.addMCPTools(ctx, &tb, b.Owner)
}

// addStaticTools adds the tools that take no lookup: fetch when the server
// has a web backend, the memory tools, which a chat with a Team Bot gets only
// as remember, and the vault's when it has a vault.
func (a *agent) addStaticTools(tb *toolbox, b port.Bot) {
	if a.web != nil {
		tb.add(fetchTool)
	}

	if b.TeamBot != "" {
		tb.add(proposeTool)
	} else {
		for _, t := range memoryTools {
			tb.add(t)
		}
	}

	if a.keys.server != nil {
		tb.add(vaultItemsTool)
		tb.add(secureFormTool)
	}
}

// addSkillTools adds the tools of owner's skills, and of its team's when
// owner is in a team.
func (a *agent) addSkillTools(ctx context.Context, tb *toolbox, owner port.AccountID) error {
	tb.add(listSkillsTool)
	tb.add(loadSkillTool)

	inTeam, err := a.inTeam(ctx, owner)
	if err != nil {
		return err
	}

	if inTeam {
		tb.add(listTeamSkillsTool)
		tb.add(loadTeamSkillTool)
	}

	return nil
}

// addComputerTools adds the tools that use the computer. A media tool is
// one: what it makes is saved on the computer, the one place both the
// person and the agent reach.
func (a *agent) addComputerTools(tb *toolbox, caps port.ModelCapabilities, rootCommands bool) {
	if caps.ImageInput && caps.Computer != "" {
		tb.add(computerTool)
		tb.builtinComputer = caps.Computer != port.ComputerFunctions
	}

	tb.add(shellFor(rootCommands))
	tb.add(readFilesTool)
	tb.add(writeFileTool)

	if a.browsers != nil {
		tb.add(browserTool)
	}

	if a.browsers != nil && a.keys.server != nil {
		tb.add(fillFormTool)
	}

	a.addMeetingTools(tb)

	if a.media != nil {
		for _, t := range mediaTools {
			if a.media.Offers(t.kind) {
				tb.add(t.tool)
			}
		}
	}
}

// digest freezes call: the HMAC, under the server's key, of the tool's name
// and the exact argument bytes.
func (a *agent) digest(call port.ToolCall) port.CallDigest {
	mac := hmac.New(sha256.New, a.digestKey)
	mac.Write([]byte(call.Name))
	mac.Write([]byte{0})
	mac.Write(call.Args)

	var d port.CallDigest
	mac.Sum(d[:0])

	return d
}

// execute runs the frozen call p, only with g covering its digest
// (Invariant 3).
func (p prepared) execute(ctx context.Context, env *taskEnv, g approval.Grant) (toolResult, error) {
	if !g.Covers(p.digest) {
		return toolResult{}, errNoGrant
	}

	return p.run(ctx, env, granted{g, p.digest})
}

// call runs one tool call and returns its result for the model. An error
// it returns ends the task; a call that fails is a failed result, with the
// screen when the model's built-in computer tool needs one.
func (r *runner) call(ctx context.Context, call port.ToolCall, tools toolbox) (port.ToolResultPart, error) {
	res, err := r.runCall(ctx, call, tools)
	if err != nil {
		return port.ToolResultPart{}, err
	}

	return r.withScreen(ctx, call, res), nil
}

func (r *runner) runCall(ctx context.Context, call port.ToolCall, tools toolbox) (port.ToolResultPart, error) {
	t, ok := tools.tools[call.Name]
	if !ok {
		return failedResult(call.ID, fmt.Sprintf("no tool is named %q", call.Name), false), nil
	}

	info := t.info()
	rec := port.ToolCallRecord{Task: r.task, ID: call.ID, Tool: call.Name, Effect: info.effect, Digest: r.a.digest(call)}

	p, err := r.prepare(ctx, t, call.Args)
	if err != nil {
		if endsTask(ctx, err) {
			return port.ToolResultPart{}, err
		}

		rec.Status = port.CallFailed

		return failedResult(call.ID, err.Error(), false), r.storeCall(ctx, rec, finished(r.bot, rec))
	}

	p.digest, rec.Effect = rec.Digest, p.effect

	g, err := r.admit(ctx, call, rec, p)

	switch {
	case errors.Is(err, errNotGranted):
		return failedResult(call.ID, err.Error(), false), nil
	case err != nil:
		return port.ToolResultPart{}, err
	}

	out, err := p.execute(ctx, r.env, g)
	if endsTask(ctx, err) {
		return port.ToolResultPart{}, err
	}

	if out, err = r.env.scrubResult(ctx, out, err); err != nil {
		return port.ToolResultPart{}, err
	}

	rec.Status, rec.ResultBytes = out.status(), out.bytes

	res := port.ToolResultPart{CallID: call.ID, Parts: out.parts, Untrusted: info.untrusted, Failed: out.failed}

	return res, r.finishCall(ctx, rec, imagesOf(res))
}

// prepare decodes args for t into a call ready to run, acting on the path
// the guest resolves the one it names to, for a tool whose calls name one.
// The call's target, which its card, its review.denied and Auto Review
// show, has every vault value masked: a path the guest resolved can hold
// one that the model never wrote.
func (r *runner) prepare(ctx context.Context, t tool, args json.RawMessage) (prepared, error) {
	p, err := t.prepare(args)
	if err == nil && p.resolve != nil {
		p, err = p.resolve(ctx, r.env)
	}

	if err == nil && p.targetNow != nil {
		p.target, err = p.targetNow(ctx, r.env)
	}

	if err != nil {
		return p, err
	}

	s, err := r.env.scrubber(ctx)
	if err != nil {
		return prepared{}, err
	}

	p.target = s.text(p.target)

	return p, nil
}

// endsTask reports whether err, from a tool, ends the task rather than
// the call: ctx ended, or the task failed.
func endsTask(ctx context.Context, err error) bool {
	return err != nil && (ctx.Err() != nil || errors.As(err, new(*taskEnd)))
}

// admit rules on call by the decision table and returns the grant that lets
// it run, with the call recorded as running. A call the table denies, or
// whose card allows nothing, is recorded as denied and fails with an error
// wrapping errNotGranted.
func (r *runner) admit(ctx context.Context, call port.ToolCall, rec port.ToolCallRecord, p prepared) (approval.Grant, error) {
	match, err := r.match(ctx, p.scope)
	if err != nil {
		return approval.Grant{}, err
	}

	c := approval.Call{Digest: p.digest, Effect: p.effect, Match: match.Kind, Tainted: r.tainted, WritesMemory: p.writesMemory}

	var review *port.AutoReview
	if c.Reviewed() {
		if review, err = r.review(ctx, call, p); err != nil {
			return approval.Grant{}, err
		}
	}

	ruling := approval.Rule(c, review)

	switch ruling.Outcome {
	case approval.Run:
		rec.Status = port.CallRunning

		return ruling.Grant, r.storeCall(ctx, rec)
	case approval.Deny:
		rec.Status = port.CallDenied
		denied := port.ReviewDenied{
			Task: r.task, Call: rec.ID, Tool: rec.Tool, Digest: rec.Digest, Action: p.action, Target: p.target, Reason: review.Reason,
		}

		if err := r.storeCall(ctx, rec, fact{botStream(r.bot), denied}, finished(r.bot, rec)); err != nil {
			return approval.Grant{}, err
		}

		return approval.Grant{}, errReviewDenied
	default:
		card, err := r.cardFor(ctx, rec, p)
		if err != nil {
			return approval.Grant{}, err
		}

		card.Review = review
		if ruling.Offer {
			card.Scope = offeredScope(p.scope)
		}

		return r.approve(ctx, rec, card)
	}
}

// match returns what the built-in rules and the task owner's rules say of
// the call scope.
func (r *runner) match(ctx context.Context, scope port.CallScope) (port.RuleMatch, error) {
	var rules []port.Rule

	err := r.a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		rules, err = rulesOf(ctx, tx, r.env.owner)

		return err
	})

	return port.MatchRules(rules, scope), err
}

func failedResult(id port.ToolCallID, text string, untrusted bool) port.ToolResultPart {
	return port.ToolResultPart{CallID: id, Parts: []port.Part{port.TextPart{Text: text}}, Untrusted: untrusted, Failed: true}
}

// storeCall stores a new call and logs tool.called, then after, such as
// the call's tool.finished when it ended before it ran.
func (r *runner) storeCall(ctx context.Context, rec port.ToolCallRecord, after ...fact) error {
	return r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if err := tx.CreateToolCall(ctx, rec); err != nil {
			return err
		}

		return appendEvents(ctx, tx, botStream(r.bot), append([]fact{called(r.bot, rec)}, after...)...)
	})
}

// finishCall stores how a call ended and logs tool.finished. The images the
// call's result shows are held for the task: the transcript names them only
// once every call of the step has ended, and a call that waits on a card
// can take 30 days.
func (r *runner) finishCall(ctx context.Context, rec port.ToolCallRecord, images []port.BlobRef) error {
	return r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if err := tx.UpdateToolCall(ctx, rec); err != nil {
			return err
		}

		if err := tx.HoldBlobs(ctx, r.task, images...); err != nil {
			return err
		}

		return appendEvents(ctx, tx, botStream(r.bot), finished(r.bot, rec))
	})
}

func called(bot port.BotID, rec port.ToolCallRecord) fact {
	return fact{botStream(bot), port.ToolCalled{Task: rec.Task, Call: rec.ID, Tool: rec.Tool, Effect: rec.Effect, Digest: rec.Digest}}
}

func finished(bot port.BotID, rec port.ToolCallRecord) fact {
	return fact{botStream(bot), port.ToolFinished{Task: rec.Task, Call: rec.ID, Status: rec.Status, ResultBytes: rec.ResultBytes}}
}

// cardFor returns a new card for the frozen call rec, prepared as p.
func (r *runner) cardFor(ctx context.Context, rec port.ToolCallRecord, p prepared) (port.ApprovalCard, error) {
	card := port.ApprovalCard{
		ID:        port.ApprovalID(rand.Text()),
		Task:      r.task,
		Call:      rec.ID,
		Tool:      rec.Tool,
		Digest:    rec.Digest,
		Action:    p.action,
		Target:    p.target,
		VaultItem: p.vaultItem,
		ExpiresAt: r.origin.CardExpiry(time.Now()),
	}
	if r.tainted {
		card.Taint = taintReason
	}

	if p.cardTarget == nil {
		return card, nil
	}

	var err error
	card.Target, err = p.cardTarget(ctx, r.env)

	return card, err
}

// approve raises card for the frozen call rec, with every vault value
// masked in all it shows, and waits in Waiting for its first decision. The
// mask covers whatever a tool wrote on the card from the computer after
// prepare, such as the address of a page or the diff of a file. It returns
// the grant that decision makes, or an error wrapping errNotGranted, with
// the call recorded as denied, when it makes none.
func (r *runner) approve(ctx context.Context, rec port.ToolCallRecord, card port.ApprovalCard) (approval.Grant, error) {
	rec.Status, rec.Approval = port.CallAwaitingApproval, card.ID

	s, err := r.env.scrubber(ctx)
	if err != nil {
		return approval.Grant{}, err
	}

	card = s.card(card)

	err = r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if err := tx.CreateToolCall(ctx, rec); err != nil {
			return err
		}

		if err := tx.CreateApproval(ctx, card); err != nil {
			return err
		}

		raised, err := r.a.raise(ctx, tx, r.bot, notice{
			kind: port.AttentionApproval, subject: string(card.ID), title: func(name string) string { return name + " needs your approval: " + card.Action }, body: card.Target,
		})
		if err != nil {
			return err
		}

		return appendEvents(ctx, tx, botStream(r.bot), called(r.bot, rec), fact{botStream(r.bot), card}, raised)
	})
	if err != nil {
		return approval.Grant{}, err
	}

	stored, err := r.awaitDecision(ctx, card)
	if err != nil {
		return approval.Grant{}, err
	}

	g, refused := approval.FromDecision(stored, rec.Digest)
	if refused != nil {
		rec.Status = port.CallDenied
		refused = fmt.Errorf("%w: %w", errNotGranted, refused)
	} else {
		rec.Status = port.CallRunning
	}

	err = r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if err := tx.UpdateToolCall(ctx, rec); err != nil || refused == nil {
			return err
		}

		return appendEvents(ctx, tx, botStream(r.bot), finished(r.bot, rec))
	})

	return g, errors.Join(err, refused)
}

// awaitDecision waits in Waiting for the first decision on card and returns
// the card as stored with it. A card that lapses is denied by its expiry.
func (r *runner) awaitDecision(ctx context.Context, card port.ApprovalCard) (port.ApprovalRecord, error) {
	if err := r.move(ctx, port.TaskStatus{State: port.TaskWaiting}, botStream(r.bot)); err != nil {
		return port.ApprovalRecord{}, err
	}

	timer := time.NewTimer(time.Until(card.ExpiresAt))
	defer timer.Stop()

	for {
		rec, err := r.card(ctx, card.ID)
		if err != nil {
			return port.ApprovalRecord{}, err
		}

		if rec.Decision != nil {
			return rec, r.move(ctx, port.TaskStatus{State: port.TaskWorking}, botStream(r.bot))
		}

		if err := r.awaitChange(ctx, timer.C, card.ID); err != nil {
			return port.ApprovalRecord{}, err
		}
	}
}

// awaitChange waits until a card of the task is decided or card id lapses,
// which it records.
func (r *runner) awaitChange(ctx context.Context, lapse <-chan time.Time, id port.ApprovalID) error {
	select {
	case <-r.decided:
		return nil
	case <-lapse:
		return r.lapse(ctx, id)
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (r *runner) card(ctx context.Context, id port.ApprovalID) (port.ApprovalRecord, error) {
	var rec port.ApprovalRecord

	err := r.a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		rec, err = tx.Approval(ctx, id)

		return err
	})

	return rec, err
}

// lapse denies card id by its expiry, unless a decision came first.
func (r *runner) lapse(ctx context.Context, id port.ApprovalID) error {
	return r.a.tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		decided, err := r.denyCard(ctx, tx, id, port.DecidedOnExpiry)
		if err != nil {
			return err
		}

		return appendEvents(ctx, tx, botStream(r.bot), decided...)
	})
}

// appendResults appends the tool message of results, and keeps the images
// they show as the owner's: the only ones a bot's avatar may name.
func (r *runner) appendResults(ctx context.Context, tx port.RepoTx, results []port.ToolResultPart) error {
	parts := make([]port.Part, len(results))

	for i, res := range results {
		for _, ref := range imagesOf(res) {
			if err := tx.KeepImage(ctx, r.env.owner, ref); err != nil {
				return err
			}
		}

		parts[i] = res
	}

	return tx.AppendMessages(ctx, r.bot, port.Message{Role: port.MessageTool, Parts: parts})
}
