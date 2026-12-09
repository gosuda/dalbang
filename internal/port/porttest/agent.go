package porttest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// agentChecks are the contracts of the stores the agent keeps its work in.
var agentChecks = []check{
	{"BotRoundTrip", checkBotRoundTrip},
	{"BotConflicts", checkBotConflicts},
	{"BotsOldestFirst", checkBotsOldestFirst},
	{"BotUpdateKeepsOwner", checkBotUpdateKeepsOwner},
	{"TaskRoundTrip", checkTaskRoundTrip},
	{"OneOpenTaskPerBot", checkOneOpenTaskPerBot},
	{"OpenTasksInIDOrder", checkOpenTasksInIDOrder},
	{"TranscriptAppendsInOrder", checkTranscriptAppendsInOrder},
	{"TranscriptRefusesMalformed", checkTranscriptRefusesMalformed},
	{"ToolCallsFrozen", checkToolCallsFrozen},
	{"ToolCallsKeyedByTask", checkToolCallsKeyedByTask},
	{"ApprovalFirstDecisionWins", checkApprovalFirstDecisionWins},
	{"ApprovalOnlyPersonAllows", checkApprovalOnlyPersonAllows},
	{"ApprovalCardWhole", checkApprovalCardWhole},
	{"UsageSumsHalfOpenRange", checkUsageSumsHalfOpenRange},
	{"ImagesKeptPerAccount", checkImagesKeptPerAccount},
	{"RaceToStartTask", checkRaceToStartTask},
	{"RaceToDecideApproval", checkRaceToDecideApproval},
	{"AgentCodedFailuresChangeNothing", checkAgentCodedFailuresChangeNothing},
}

var grok = port.ModelRef{Provider: port.ProviderXAI, ID: "grok-4.7"}

func newBot(id port.BotID, owner port.AccountID, created time.Time) port.Bot {
	return port.Bot{
		ID:           id,
		Owner:        owner,
		Name:         "Bot " + string(id),
		Avatar:       port.BlobRefOf([]byte(id)),
		Model:        grok,
		Instructions: "Cite every page you read.",
		Status:       port.BotActive,
		CreatedAt:    created,
	}
}

func createBot(b port.Bot) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.CreateBot(ctx, b) }
}

// addBot stores a bot of a new account and returns it.
func addBot(t *testing.T, repo port.Repo) port.Bot {
	t.Helper()

	b := newBot("bot-1", addAccount(t, repo, "acc-ada", "ada@example.com").ID, created)
	commit(t, repo, createBot(b))

	return b
}

func botOf(id port.BotID) func(ctx context.Context, tx port.RepoTx) (port.Bot, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.Bot, error) { return tx.Bot(ctx, id) }
}

func newTask(id port.TaskID, bot port.BotID, s port.TaskState) port.TaskRecord {
	status := port.TaskStatus{State: s}
	if s == port.TaskFailed {
		status.Problem = port.ProblemBudget
	}

	return port.TaskRecord{ID: id, Bot: bot, Status: status, Origin: port.OriginChat, CreatedAt: created}
}

func createTask(rec port.TaskRecord) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.CreateTask(ctx, rec) }
}

func setTaskStatus(id port.TaskID, s port.TaskStatus) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.SetTaskStatus(ctx, id, s) }
}

func taskOf(id port.TaskID) func(ctx context.Context, tx port.RepoTx) (port.TaskRecord, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.TaskRecord, error) { return tx.Task(ctx, id) }
}

func openTaskOf(bot port.BotID) func(ctx context.Context, tx port.RepoTx) (port.TaskRecord, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.TaskRecord, error) { return tx.OpenTask(ctx, bot) }
}

// addTask stores a working task of a new bot and returns it.
func addTask(t *testing.T, repo port.Repo) port.TaskRecord {
	t.Helper()

	rec := newTask("task-1", addBot(t, repo).ID, port.TaskWorking)
	commit(t, repo, createTask(rec))

	return rec
}

func newCall(task port.TaskID, id port.ToolCallID) port.ToolCallRecord {
	return port.ToolCallRecord{
		Task:     task,
		ID:       id,
		Tool:     "send_mail",
		Effect:   port.EffectGated,
		Digest:   port.CallDigest(newHash()),
		Status:   port.CallAwaitingApproval,
		Approval: port.ApprovalID("card-" + id),
	}
}

func createCall(rec port.ToolCallRecord) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.CreateToolCall(ctx, rec) }
}

func callOf(task port.TaskID, id port.ToolCallID) func(ctx context.Context, tx port.RepoTx) (port.ToolCallRecord, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.ToolCallRecord, error) {
		return tx.ToolCall(ctx, task, id)
	}
}

func callsOf(task port.TaskID) func(ctx context.Context, tx port.RepoTx) ([]port.ToolCallRecord, error) {
	return func(ctx context.Context, tx port.RepoTx) ([]port.ToolCallRecord, error) {
		return tx.ToolCalls(ctx, task)
	}
}

func newCard(call port.ToolCallRecord) port.ApprovalCard {
	return port.ApprovalCard{
		ID:        call.Approval,
		Task:      call.Task,
		Call:      call.ID,
		Tool:      call.Tool,
		Digest:    call.Digest,
		Action:    "Send an email",
		Target:    "grace@example.com",
		ExpiresAt: created.Add(10 * time.Minute),
	}
}

// addCard stores a gated call of a new task and its card, and returns the
// card.
func addCard(t *testing.T, repo port.Repo) port.ApprovalCard {
	t.Helper()

	call := newCall(addTask(t, repo).ID, "call-1")
	card := newCard(call)
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return errors.Join(tx.CreateToolCall(ctx, call), tx.CreateApproval(ctx, card))
	})

	return card
}

func approvalOf(id port.ApprovalID) func(ctx context.Context, tx port.RepoTx) (port.ApprovalRecord, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.ApprovalRecord, error) { return tx.Approval(ctx, id) }
}

func decide(id port.ApprovalID, d port.CardDecision) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.DecideApproval(ctx, id, d) }
}

func transcriptOf(bot port.BotID) func(ctx context.Context, tx port.RepoTx) ([]port.Message, error) {
	return func(ctx context.Context, tx port.RepoTx) ([]port.Message, error) { return tx.Transcript(ctx, bot) }
}

func appendMessages(bot port.BotID, msgs ...port.Message) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.AppendMessages(ctx, bot, msgs...) }
}

// writesToAgentTables commits a bot of owner with a task, a gated call and
// its card, and returns writes that change each of them and add one of
// each, the new ones of newOwner, which the writes before them create. Its
// check is the part of writesToEveryTable's for these tables.
func writesToAgentTables(t *testing.T, repo port.Repo, owner, newOwner port.AccountID) (writes txFunc, leftNoTrace func()) {
	t.Helper()

	bot := newBot("bot-kept", owner, created)
	task := newTask("task-kept", bot.ID, port.TaskWaiting)
	call := newCall(task.ID, "call-kept")
	card := newCard(call)
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return errors.Join(tx.CreateBot(ctx, bot), tx.CreateTask(ctx, task), tx.CreateToolCall(ctx, call), tx.CreateApproval(ctx, card))
	})

	renamed, denied := bot, call
	renamed.Name, denied.Status = "Renamed", port.CallDenied
	addedBot := newBot("bot-new", newOwner, created)
	addedTask := newTask("task-new", addedBot.ID, port.TaskIdle)
	addedCall := newCall(addedTask.ID, "call-new")
	usage := port.UsageRecord{Bot: bot.ID, Account: owner, Task: task.ID, Model: grok, Tokens: port.TokenUsage{Input: 1, Output: 1}}
	writes = func(ctx context.Context, tx port.RepoTx) error {
		return errors.Join(
			tx.UpdateBot(ctx, renamed),
			tx.SetTaskStatus(ctx, task.ID, port.TaskStatus{State: port.TaskDone, Stopped: true}),
			tx.UpdateToolCall(ctx, denied),
			tx.DecideApproval(ctx, card.ID, port.CardDecision{Verdict: port.VerdictDeny, Source: port.DecidedByStop, At: created}),
			tx.AppendMessages(ctx, bot.ID, sampleTranscript()...),
			tx.RecordUsage(ctx, created, usage),
			tx.CreateBot(ctx, addedBot),
			tx.CreateTask(ctx, addedTask),
			tx.CreateToolCall(ctx, addedCall),
			tx.CreateApproval(ctx, newCard(addedCall)),
		)
	}

	leftNoTrace = func() {
		t.Helper()

		equalBot(t, "bot the failed transaction renamed", read(t, repo, botOf(bot.ID)), bot)
		equalTask(t, "task the failed transaction stopped", read(t, repo, taskOf(task.ID)), task)
		equal(t, "call the failed transaction denied", read(t, repo, callOf(task.ID, call.ID)), call)
		equalApproval(t, "card the failed transaction decided", read(t, repo, approvalOf(card.ID)), port.ApprovalRecord{Card: card})
		if got := read(t, repo, transcriptOf(bot.ID)); len(got) != 0 {
			t.Errorf("transcript after the failed append = %+v, want none", got)
		}
		equal(t, "tokens after the failed record", read(t, repo, func(ctx context.Context, tx port.RepoTx) (port.TokenUsage, error) {
			return tx.AccountTokens(ctx, owner, created, created.Add(time.Nanosecond))
		}), port.TokenUsage{})
		failsWith(t, repo, port.ErrNotFound, onlyErr(botOf(addedBot.ID)))
		failsWith(t, repo, port.ErrNotFound, onlyErr(taskOf(addedTask.ID)))
		failsWith(t, repo, port.ErrNotFound, onlyErr(callOf(addedTask.ID, addedCall.ID)))
		failsWith(t, repo, port.ErrNotFound, onlyErr(approvalOf(addedCall.Approval)))
	}

	return writes, leftNoTrace
}

// checkAgentCodedFailuresChangeNothing: a create on a taken key, a second
// open task and a second decision fail with ErrConflict, leave no part of
// their write behind, and fn goes on and commits what else it wrote.
func checkAgentCodedFailuresChangeNothing(t *testing.T, repo port.Repo) {
	card := addCard(t, repo)
	task := read(t, repo, taskOf(card.Task))
	bot := read(t, repo, botOf(task.Bot))
	first := port.CardDecision{Verdict: port.VerdictDeny, Source: port.DecidedByPerson, At: created}
	commit(t, repo, decide(card.ID, first))

	impostor := newBot(bot.ID, bot.Owner, created.Add(time.Hour))
	impostor.Name = "Impostor"
	var errs []error
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		errs = []error{
			tx.CreateBot(ctx, impostor),
			tx.CreateTask(ctx, newTask("task-2", bot.ID, port.TaskIdle)),
			tx.SetTaskStatus(ctx, task.ID, port.TaskStatus{State: port.TaskDone}),
			tx.CreateTask(ctx, newTask("task-2", bot.ID, port.TaskIdle)),
			tx.DecideApproval(ctx, card.ID, port.CardDecision{Verdict: port.VerdictAllowOnce, Source: port.DecidedByPerson, At: created}),
			tx.CreateToolCall(ctx, newCall(task.ID, card.Call)),
		}

		return nil
	})

	want := []error{port.ErrConflict, port.ErrConflict, nil, nil, port.ErrConflict, port.ErrConflict}
	for i, err := range errs {
		if !errors.Is(err, want[i]) {
			t.Errorf("write %d: error %v, want %v", i, err, want[i])
		}
	}
	equalBot(t, "bot after a conflicting create", read(t, repo, botOf(bot.ID)), bot)
	equalTask(t, "the task the same fn started", read(t, repo, openTaskOf(bot.ID)), newTask("task-2", bot.ID, port.TaskIdle))
	equalApproval(t, "card after a second decision", read(t, repo, approvalOf(card.ID)), port.ApprovalRecord{Card: card, Decision: &first})
	equal(t, "calls after a conflicting create", len(read(t, repo, callsOf(task.ID))), 1)
}

// checkBotRoundTrip: a bot comes back with every field it was created with.
func checkBotRoundTrip(t *testing.T, repo port.Repo) {
	b := addBot(t, repo)

	equalBot(t, "stored bot", read(t, repo, botOf(b.ID)), b)
	failsWith(t, repo, port.ErrNotFound, onlyErr(botOf("bot-missing")))
}

// checkBotConflicts: a taken ID fails with ErrConflict and keeps the bot
// stored first; a bot of a missing account is refused.
func checkBotConflicts(t *testing.T, repo port.Repo) {
	b := addBot(t, repo)
	other := newBot(b.ID, b.Owner, created.Add(time.Hour))
	other.Name = "Impostor"

	failsWith(t, repo, port.ErrConflict, createBot(other))
	equalBot(t, "bot after a conflicting create", read(t, repo, botOf(b.ID)), b)
	refused(t, repo, "CreateBot for a missing account", createBot(newBot("bot-2", "acc-missing", created)))
}

// checkBotsOldestFirst: an owner's list holds only their bots, archived too,
// by creation time and then ID, whatever the order they were stored in; the
// text order of the times disagrees with their order on purpose.
func checkBotsOldestFirst(t *testing.T, repo port.Repo) {
	ada := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	bob := addAccount(t, repo, "acc-bob", "bob@example.com").ID
	at := created.Truncate(time.Second)
	want := []port.Bot{
		newBot("bot-c", ada, at),
		newBot("bot-a", ada, at.Add(500*time.Millisecond)),
		newBot("bot-b", ada, at.Add(500*time.Millisecond)),
		newBot("bot-0", ada, at.Add(time.Second)),
	}
	want[1].Status = port.BotArchived

	for _, i := range []int{3, 1, 0, 2} {
		commit(t, repo, createBot(want[i]))
	}
	commit(t, repo, createBot(newBot("bot-bob", bob, at)))

	got := read(t, repo, func(ctx context.Context, tx port.RepoTx) ([]port.Bot, error) { return tx.Bots(ctx, ada) })
	if len(got) != len(want) {
		t.Fatalf("got %d bots, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		equalBot(t, fmt.Sprintf("bot %d of the list", i), got[i], want[i])
	}

	none := read(t, repo, func(ctx context.Context, tx port.RepoTx) ([]port.Bot, error) { return tx.Bots(ctx, "acc-missing") })
	if len(none) != 0 {
		t.Errorf("bots of a missing account = %+v, want none", none)
	}
}

// checkBotUpdateKeepsOwner: an update replaces the settings and status, but
// a bot never changes hands or creation time; a missing bot is not found.
func checkBotUpdateKeepsOwner(t *testing.T, repo port.Repo) {
	b := addBot(t, repo)
	thief := addAccount(t, repo, "acc-eve", "eve@example.com").ID

	update := b
	update.Owner, update.CreatedAt = thief, created.Add(time.Hour)
	update.Name, update.Avatar, update.Instructions, update.Status = "Renamed", "", "", port.BotArchived
	update.Model = port.ModelRef{Provider: port.ProviderAnthropic, ID: "claude-opus-5-5"}
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.UpdateBot(ctx, update) })

	want := update
	want.Owner, want.CreatedAt = b.Owner, b.CreatedAt
	equalBot(t, "updated bot", read(t, repo, botOf(b.ID)), want)

	missing := newBot("bot-missing", b.Owner, created)
	failsWith(t, repo, port.ErrNotFound, func(ctx context.Context, tx port.RepoTx) error { return tx.UpdateBot(ctx, missing) })
}

// checkTaskRoundTrip: a task and each status it is set to come back whole,
// problem, stop mark and origin included, and a task of no known origin is
// refused.
func checkTaskRoundTrip(t *testing.T, repo port.Repo) {
	rec := addTask(t, repo)
	equalTask(t, "stored task", read(t, repo, taskOf(rec.ID)), rec)

	for _, s := range []port.TaskStatus{
		{State: port.TaskBlocked, Problem: port.ProblemComputer},
		{State: port.TaskDone, Stopped: true},
	} {
		commit(t, repo, setTaskStatus(rec.ID, s))
		rec.Status = s
		equalTask(t, "task after its status was set", read(t, repo, taskOf(rec.ID)), rec)
	}

	failsWith(t, repo, port.ErrNotFound, onlyErr(taskOf("task-missing")))
	failsWith(t, repo, port.ErrNotFound, setTaskStatus("task-missing", port.TaskStatus{State: port.TaskThinking}))
	failsWith(t, repo, port.ErrConflict, createTask(newTask(rec.ID, rec.Bot, port.TaskDone)))
	refused(t, repo, "CreateTask for a missing bot", createTask(newTask("task-2", "bot-missing", port.TaskIdle)))

	background := newTask("task-background", rec.Bot, port.TaskDone)
	background.Origin = port.OriginBackground
	commit(t, repo, createTask(background))
	equalTask(t, "background task", read(t, repo, taskOf(background.ID)), background)

	for _, origin := range []port.TaskOrigin{"", "routine"} {
		unknown := newTask(port.TaskID("task-origin-"+origin), rec.Bot, port.TaskDone)
		unknown.Origin = origin
		refused(t, repo, "CreateTask of origin "+string(origin), createTask(unknown))
	}
}

// checkOneOpenTaskPerBot: a bot holds any number of ended tasks but one that
// has not ended, whether a second would come by a create or by a status
// set, and another bot is not held back by it. An ended task opens again
// once its bot has no other open task.
func checkOneOpenTaskPerBot(t *testing.T, repo port.Repo) {
	open := addTask(t, repo)
	other := newBot("bot-2", read(t, repo, botOf(open.Bot)).Owner, created)
	commit(t, repo, createBot(other))

	commit(t, repo, createTask(newTask("task-done", open.Bot, port.TaskDone)))
	commit(t, repo, createTask(newTask("task-failed", open.Bot, port.TaskFailed)))
	commit(t, repo, createTask(newTask("task-other", other.ID, port.TaskIdle)))
	failsWith(t, repo, port.ErrConflict, createTask(newTask("task-2", open.Bot, port.TaskIdle)))
	failsWith(t, repo, port.ErrConflict, setTaskStatus("task-done", port.TaskStatus{State: port.TaskThinking}))
	equalTask(t, "open task", read(t, repo, openTaskOf(open.Bot)), open)

	commit(t, repo, setTaskStatus(open.ID, port.TaskStatus{State: port.TaskDone}))
	failsWith(t, repo, port.ErrNotFound, onlyErr(openTaskOf(open.Bot)))
	commit(t, repo, createTask(newTask("task-2", open.Bot, port.TaskIdle)))
	equalTask(t, "the next open task", read(t, repo, openTaskOf(open.Bot)), newTask("task-2", open.Bot, port.TaskIdle))

	commit(t, repo, setTaskStatus("task-2", port.TaskStatus{State: port.TaskFailed, Problem: port.ProblemBudget}))
	reopened := newTask("task-done", open.Bot, port.TaskThinking)
	commit(t, repo, setTaskStatus(reopened.ID, reopened.Status))
	equalTask(t, "the reopened task", read(t, repo, openTaskOf(open.Bot)), reopened)
}

// checkRaceToStartTask: messages posted at once that each find no open task
// start one task between them.
func checkRaceToStartTask(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)

	errs := race(t, repo, func(i int) txFunc {
		return func(ctx context.Context, tx port.RepoTx) error {
			if _, err := tx.OpenTask(ctx, bot.ID); !errors.Is(err, port.ErrNotFound) {
				return errors.Join(port.ErrConflict, err)
			}

			return tx.CreateTask(ctx, newTask(port.TaskID(fmt.Sprintf("task-%d", i)), bot.ID, port.TaskIdle))
		}
	})

	winner := oneWins(t, errs, port.ErrConflict)
	equal(t, "the open task", read(t, repo, openTaskOf(bot.ID)).ID, port.TaskID(fmt.Sprintf("task-%d", winner)))
}

// checkOpenTasksInIDOrder: the listing holds every task that has not ended,
// of every bot, in ID byte order, and none that has.
func checkOpenTasksInIDOrder(t *testing.T, repo port.Repo) {
	owner := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	var want []port.TaskRecord
	for i, s := range []port.TaskState{port.TaskWaiting, port.TaskDone, port.TaskIdle, port.TaskFailed, port.TaskBlocked} {
		bot := port.BotID(fmt.Sprintf("bot-%d", i))
		commit(t, repo, createBot(newBot(bot, owner, created)))

		rec := newTask(port.TaskID(fmt.Sprintf("task-%d", 4-i)), bot, s)
		if s == port.TaskBlocked {
			rec.Status.Problem = port.ProblemModel
		}
		commit(t, repo, createTask(rec))

		if !s.Ended() {
			want = append(want, rec)
		}
	}
	slices.Reverse(want)

	got := read(t, repo, func(ctx context.Context, tx port.RepoTx) ([]port.TaskRecord, error) { return tx.OpenTasks(ctx) })
	if len(got) != len(want) {
		t.Fatalf("got %d open tasks, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		equalTask(t, fmt.Sprintf("open task %d", i), got[i], want[i])
	}
}

// checkTranscriptAppendsInOrder: messages come back in append order across
// calls, every byte of their parts kept, and a change to a message after it
// was appended or read changes nothing stored.
func checkTranscriptAppendsInOrder(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	other := newBot("bot-2", bot.Owner, created)
	commit(t, repo, createBot(other))

	if got := read(t, repo, transcriptOf(bot.ID)); len(got) != 0 {
		t.Errorf("transcript of a new bot = %+v, want none", got)
	}

	want := sampleTranscript()
	appended := sampleTranscript()
	commit(t, repo, appendMessages(bot.ID, appended[:2]...))
	commit(t, repo, appendMessages(other.ID, port.Message{Role: port.MessageUser, Parts: []port.Part{port.TextPart{Text: "other"}}}))
	commit(t, repo, appendMessages(bot.ID, appended[2:]...))
	commit(t, repo, appendMessages(bot.ID))
	reasoningOf(t, appended)[0] ^= 0xff
	reasoningOf(t, read(t, repo, transcriptOf(bot.ID)))[0] ^= 0xff

	if got := read(t, repo, transcriptOf(bot.ID)); !reflect.DeepEqual(got, want) {
		t.Errorf("transcript = %#v, want %#v", got, want)
	}

	failsWith(t, repo, port.ErrNotFound, onlyErr(transcriptOf("bot-missing")))
}

// checkTranscriptRefusesMalformed: a message storage could not give back
// whole, or one for a missing bot, is refused, and the messages appended
// with it are not kept.
func checkTranscriptRefusesMalformed(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	ok := port.Message{Role: port.MessageUser, Parts: []port.Part{port.TextPart{Text: "hi"}}}
	bad := port.Message{Role: port.MessageAssistant, Parts: []port.Part{port.ToolCallPart{
		Call: port.ToolCall{ID: "c", Name: "browser", Args: json.RawMessage("{")},
	}}}

	refused(t, repo, "AppendMessages holding arguments that are not JSON", appendMessages(bot.ID, ok, bad))
	refused(t, repo, "AppendMessages for a missing bot", appendMessages("bot-missing", ok))
	refused(t, repo, "AppendMessages of no messages for a missing bot", appendMessages("bot-missing"))
	if got := read(t, repo, transcriptOf(bot.ID)); len(got) != 0 {
		t.Errorf("transcript after a refused append = %+v, want none", got)
	}
}

// reasoningOf returns the bytes of the continuation sampleTranscript puts
// first in its assistant message.
func reasoningOf(t *testing.T, transcript []port.Message) []byte {
	t.Helper()

	c, ok := transcript[1].Parts[0].(port.Continuation)
	if !ok {
		t.Fatalf("part 0 of message 1 is a %T, want a continuation", transcript[1].Parts[0])
	}

	return c.Data
}

// sampleTranscript returns a fresh copy of a transcript with every kind of
// part.
func sampleTranscript() []port.Message {
	args := json.RawMessage(`{ "to" : "grace@example.com", "body": "<b>hi</b>" }`)

	return []port.Message{
		{Role: port.MessageUser, Parts: []port.Part{port.TextPart{Text: "mail Grace"}, port.ImagePart{PNG: "sha256-1"}}},
		{Role: port.MessageAssistant, Parts: []port.Part{
			port.Continuation{Producer: grok, Data: []byte("encrypted reasoning")},
			port.TextPart{Text: "Mailing her.", Citations: []port.Citation{{URL: "https://x.ai", Title: "xAI"}}},
			port.ToolCallPart{Call: port.ToolCall{ID: "call-1", Name: "send_mail", Args: args}},
		}},
		{Role: port.MessageTool, Parts: []port.Part{port.ToolResultPart{
			CallID: "call-1", Parts: []port.Part{port.TextPart{Text: "sent"}}, Untrusted: true,
		}}},
	}
}

// checkToolCallsFrozen: a call comes back whole; an update changes only its
// status and result size; calls list in creation order whatever their IDs.
func checkToolCallsFrozen(t *testing.T, repo port.Repo) {
	task := addTask(t, repo)
	calls := []port.ToolCallRecord{newCall(task.ID, "call-b"), newCall(task.ID, "call-a"), newCall(task.ID, "call-c")}
	calls[2].Effect, calls[2].Status, calls[2].Approval = port.EffectRead, port.CallRunning, ""
	if got := read(t, repo, callsOf(task.ID)); len(got) != 0 {
		t.Errorf("calls of a new task = %+v, want none", got)
	}
	for _, c := range calls {
		commit(t, repo, createCall(c))
	}

	equal(t, "stored call", read(t, repo, callOf(task.ID, "call-a")), calls[1])

	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		update := newCall(task.ID, "call-b")
		update.Tool, update.Effect, update.Approval = "browser", port.EffectRead, ""
		update.Status, update.ResultBytes = port.CallSucceeded, 1234

		return tx.UpdateToolCall(ctx, update)
	})
	calls[0].Status, calls[0].ResultBytes = port.CallSucceeded, 1234
	equal(t, "updated call", read(t, repo, callOf(task.ID, "call-b")), calls[0])

	got := read(t, repo, callsOf(task.ID))
	if !slices.Equal(got, calls) {
		t.Errorf("calls of the task = %+v, want %+v", got, calls)
	}

	failsWith(t, repo, port.ErrConflict, createCall(newCall(task.ID, "call-a")))
	failsWith(t, repo, port.ErrNotFound, onlyErr(callOf(task.ID, "call-missing")))
	failsWith(t, repo, port.ErrNotFound, func(ctx context.Context, tx port.RepoTx) error {
		return tx.UpdateToolCall(ctx, newCall(task.ID, "call-missing"))
	})
	failsWith(t, repo, port.ErrNotFound, onlyErr(callsOf("task-missing")))
	refused(t, repo, "CreateToolCall for a missing task", createCall(newCall("task-missing", "call-a")))
}

// checkToolCallsKeyedByTask: a call is known by its task and ID together,
// so two tasks hold calls of one ID side by side, each task lists only its
// own, and an update to one leaves the other as it was.
func checkToolCallsKeyedByTask(t *testing.T, repo port.Repo) {
	first := addTask(t, repo)
	bot := newBot("bot-2", read(t, repo, botOf(first.Bot)).Owner, created)
	second := newTask("task-2", bot.ID, port.TaskWorking)
	commit(t, repo, createBot(bot))
	commit(t, repo, createTask(second))

	ofFirst, ofSecond := newCall(first.ID, "call-1"), newCall(second.ID, "call-1")
	commit(t, repo, createCall(ofFirst))
	commit(t, repo, createCall(ofSecond))
	ofSecond.Status, ofSecond.ResultBytes = port.CallSucceeded, 7
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.UpdateToolCall(ctx, ofSecond) })

	equal(t, "call of the first task", read(t, repo, callOf(first.ID, "call-1")), ofFirst)
	equal(t, "call of the second task", read(t, repo, callOf(second.ID, "call-1")), ofSecond)
	for task, want := range map[port.TaskID]port.ToolCallRecord{first.ID: ofFirst, second.ID: ofSecond} {
		if got := read(t, repo, callsOf(task)); !slices.Equal(got, []port.ToolCallRecord{want}) {
			t.Errorf("calls of %s = %+v, want %+v", task, got, want)
		}
	}
}

// checkApprovalFirstDecisionWins: a card comes back whole and undecided; the
// first decision is kept, and a second fails with ErrConflict whatever it
// says. A card of a missing call is refused.
func checkApprovalFirstDecisionWins(t *testing.T, repo port.Repo) {
	card := addCard(t, repo)

	equalApproval(t, "new card", read(t, repo, approvalOf(card.ID)), port.ApprovalRecord{Card: card})

	first := port.CardDecision{Verdict: port.VerdictDeny, Source: port.DecidedOnExpiry, At: created.Add(10 * time.Minute)}
	commit(t, repo, decide(card.ID, first))
	failsWith(t, repo, port.ErrConflict, decide(card.ID, first))
	failsWith(t, repo, port.ErrConflict, decide(card.ID, port.CardDecision{
		Verdict: port.VerdictAllowOnce, Source: port.DecidedByPerson, At: created.Add(11 * time.Minute),
	}))

	got := read(t, repo, approvalOf(card.ID))
	equalApproval(t, "decided card", got, port.ApprovalRecord{Card: card, Decision: &first})
	got.Decision.Verdict = port.VerdictAllowOnce
	equalApproval(t, "decided card after changing a read", read(t, repo, approvalOf(card.ID)), port.ApprovalRecord{Card: card, Decision: &first})

	failsWith(t, repo, port.ErrConflict, func(ctx context.Context, tx port.RepoTx) error { return tx.CreateApproval(ctx, card) })
	failsWith(t, repo, port.ErrNotFound, onlyErr(approvalOf("card-missing")))
	failsWith(t, repo, port.ErrNotFound, decide("card-missing", first))

	orphan := card
	orphan.ID, orphan.Call = "card-orphan", "call-missing"
	refused(t, repo, "CreateApproval for a missing call", func(ctx context.Context, tx port.RepoTx) error {
		return tx.CreateApproval(ctx, orphan)
	})
}

// checkApprovalOnlyPersonAllows: storage refuses a decision that lets a call
// run without a person, or that names an unknown verdict or source, and the
// card stays undecided (Invariant 3).
func checkApprovalOnlyPersonAllows(t *testing.T, repo port.Repo) {
	card := addCard(t, repo)

	for _, d := range []port.CardDecision{
		{Verdict: port.VerdictAllowOnce, Source: port.DecidedOnExpiry, At: created},
		{Verdict: port.VerdictAllowOnce, Source: port.DecidedByStop, At: created},
		{Verdict: port.VerdictAllowOnce, Source: port.DecidedOnAbandon, At: created},
		{Verdict: port.VerdictAlwaysAllow, Source: port.DecidedOnExpiry, At: created, Rule: "rule-1"},
		{Verdict: port.VerdictAlwaysAllow, Source: port.DecidedByPerson, At: created},
		{Verdict: port.VerdictAllowOnce, Source: port.DecidedByPerson, At: created, Rule: "rule-1"},
		{Verdict: "allow_always", Source: port.DecidedByPerson, At: created},
		{Verdict: port.VerdictDeny, Source: "voice", At: created},
	} {
		refused(t, repo, fmt.Sprintf("%s by %s", d.Verdict, d.Source), decide(card.ID, d))
	}

	equalApproval(t, "card after refused decisions", read(t, repo, approvalOf(card.ID)), port.ApprovalRecord{Card: card})
}

// checkRaceToDecideApproval: devices deciding one card at once, each after
// reading it undecided, leave one decision, the winner's.
func checkRaceToDecideApproval(t *testing.T, repo port.Repo) {
	card := addCard(t, repo)
	decisions := make([]port.CardDecision, racers)
	for i := range decisions {
		decisions[i] = port.CardDecision{Verdict: port.VerdictDeny, Source: port.DecidedByPerson, At: created.Add(time.Duration(i) * time.Second)}
		if i%2 == 0 {
			decisions[i].Verdict = port.VerdictAllowOnce
		}
	}

	errs := race(t, repo, func(i int) txFunc {
		return func(ctx context.Context, tx port.RepoTx) error {
			rec, err := tx.Approval(ctx, card.ID)
			if err != nil {
				return err
			}
			if rec.Decision != nil {
				return port.ErrConflict
			}

			return tx.DecideApproval(ctx, card.ID, decisions[i])
		}
	})

	winner := oneWins(t, errs, port.ErrConflict)
	equalApproval(t, "decided card", read(t, repo, approvalOf(card.ID)), port.ApprovalRecord{Card: card, Decision: &decisions[winner]})
}

// checkUsageSumsHalfOpenRange: the sum counts the account's records at or
// after from and before to, to the nanosecond, so two months that meet
// count a record at the turn once; other accounts' records do not count.
// The count of a task's model calls is its records of every account.
func checkUsageSumsHalfOpenRange(t *testing.T, repo port.Repo) {
	task := addTask(t, repo)
	ada := read(t, repo, botOf(task.Bot)).Owner
	bob := addAccount(t, repo, "acc-bob", "bob@example.com").ID
	turn := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

	used := func(account port.AccountID, at time.Time, tokens port.TokenUsage) txFunc {
		rec := port.UsageRecord{Bot: task.Bot, Account: account, Task: task.ID, Model: grok, Tokens: tokens}

		return func(ctx context.Context, tx port.RepoTx) error { return tx.RecordUsage(ctx, at, rec) }
	}
	commit(t, repo, used(ada, turn.Add(-time.Nanosecond), port.TokenUsage{Input: 1, CachedInput: 0, Output: 2}))
	commit(t, repo, used(ada, turn.Add(-500*time.Millisecond), port.TokenUsage{Input: 10, CachedInput: 5, Output: 20}))
	commit(t, repo, used(ada, turn, port.TokenUsage{Input: 100, CachedInput: 50, Output: 200}))
	commit(t, repo, used(ada, turn.Add(time.Nanosecond).In(time.FixedZone("KST", 9*60*60)), port.TokenUsage{Input: 1000, CachedInput: 0, Output: 2000}))
	commit(t, repo, used(bob, turn, port.TokenUsage{Input: 10000, CachedInput: 0, Output: 20000}))

	sum := func(account port.AccountID, from, to time.Time) port.TokenUsage {
		return read(t, repo, func(ctx context.Context, tx port.RepoTx) (port.TokenUsage, error) {
			return tx.AccountTokens(ctx, account, from, to)
		})
	}
	dec, _ := port.UsageMonth(turn.Add(-time.Nanosecond))
	jan, feb := port.UsageMonth(turn)
	equal(t, "December", sum(ada, dec, turn), port.TokenUsage{Input: 11, CachedInput: 5, Output: 22})
	equal(t, "January", sum(ada, jan, feb), port.TokenUsage{Input: 1100, CachedInput: 50, Output: 2200})
	equal(t, "the turn's nanosecond", sum(ada, turn, turn.Add(time.Nanosecond)), port.TokenUsage{Input: 100, CachedInput: 50, Output: 200})
	equal(t, "an account without records", sum("acc-missing", dec, turn.AddDate(1, 0, 0)), port.TokenUsage{})

	calls := func(task port.TaskID) int {
		return read(t, repo, func(ctx context.Context, tx port.RepoTx) (int, error) { return tx.TaskModelCalls(ctx, task) })
	}
	equal(t, "the task's model calls", calls(task.ID), 5)
	equal(t, "the model calls of a task without records", calls("task-missing"), 0)

	refused(t, repo, "RecordUsage for a missing account", used("acc-missing", turn, port.TokenUsage{Input: 1, CachedInput: 0, Output: 1}))
	for what, rec := range map[string]port.UsageRecord{
		"RecordUsage for a missing bot":  {Bot: "bot-missing", Account: ada, Task: task.ID, Model: grok},
		"RecordUsage for a missing task": {Bot: task.Bot, Account: ada, Task: "task-missing", Model: grok},
	} {
		refused(t, repo, what, func(ctx context.Context, tx port.RepoTx) error { return tx.RecordUsage(ctx, turn, rec) })
	}
}

// checkImagesKeptPerAccount: an image an account keeps is its alone, even
// when another account's tasks made the same bytes; keeping it again
// changes nothing, and an image of a missing account is refused.
func checkImagesKeptPerAccount(t *testing.T, repo port.Repo) {
	ada := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	bob := addAccount(t, repo, "acc-bob", "bob@example.com").ID
	shot := port.BlobRefOf([]byte("a screenshot"))

	keep := func(account port.AccountID) txFunc {
		return func(ctx context.Context, tx port.RepoTx) error { return tx.KeepImage(ctx, account, shot) }
	}
	has := func(account port.AccountID) bool {
		return read(t, repo, func(ctx context.Context, tx port.RepoTx) (bool, error) { return tx.HasImage(ctx, account, shot) })
	}

	commit(t, repo, keep(ada))
	commit(t, repo, keep(ada))
	equal(t, "ada keeps the image", has(ada), true)
	equal(t, "bob keeps ada's image", has(bob), false)

	refused(t, repo, "KeepImage for a missing account", keep("acc-missing"))
	equal(t, "a missing account keeps the image", has("acc-missing"), false)
}

func equalBot(t *testing.T, what string, got, want port.Bot) {
	t.Helper()

	got.CreatedAt, want.CreatedAt = got.CreatedAt.UTC(), want.CreatedAt.UTC()
	equal(t, what, got, want)
}

func equalTask(t *testing.T, what string, got, want port.TaskRecord) {
	t.Helper()

	got.CreatedAt, want.CreatedAt = got.CreatedAt.UTC(), want.CreatedAt.UTC()
	equal(t, what, got, want)
}

// equalApproval compares times in UTC and the decision by value.
func equalApproval(t *testing.T, what string, got, want port.ApprovalRecord) {
	t.Helper()

	type flat struct {
		card             port.ApprovalCard
		review           port.AutoReview
		scope            port.RuleScope
		reviewed, scoped bool
		decision         port.CardDecision
		decided          bool
	}
	flatten := func(r port.ApprovalRecord) flat {
		f := flat{card: r.Card, reviewed: r.Card.Review != nil, scoped: r.Card.Scope != nil}
		f.card.ExpiresAt = r.Card.ExpiresAt.UTC()
		// The pointers are compared by what they point to.
		f.card.Review, f.card.Scope = nil, nil
		if f.reviewed {
			f.review = *r.Card.Review
		}
		if f.scoped {
			f.scope = *r.Card.Scope
		}
		if r.Decision != nil {
			f.decision, f.decided = *r.Decision, true
			f.decision.At = r.Decision.At.UTC()
		}

		return f
	}
	equal(t, what, flatten(got), flatten(want))
}
