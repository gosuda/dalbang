package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"sync"

	"filippo.io/age"
	"github.com/go-co-op/gocron/v2"
	"golang.org/x/sync/semaphore"

	"gosuda.org/dalbang/internal/port"
)

// Agent is what the app runs bots with. Each nil field leaves out what it
// serves, so a server without a model offers none and creates no bot.
type Agent struct {
	// Model answers the bots' requests; nil offers no model.
	Model port.Model
	// ReviewModel is the model of Model that Auto Review asks; the zero
	// ModelRef asks each bot's own model.
	ReviewModel port.ModelRef
	// Media backs the media tools; nil offers none.
	Media port.Media
	// Web backs the fetch tool and the page watches; nil offers neither.
	Web port.Web
	// Mail backs the email triggers; nil offers none.
	Mail port.Mail
	// Scheduler runs the routines' triggers from StartRoutines until
	// Shutdown, which shuts it down; nil runs none, and webhooks still fire.
	Scheduler gocron.Scheduler
	// Browsers backs the browser tool; nil offers none.
	Browsers port.BrowserDialer
	// Budget bounds each account's tokens a month; 0 means none.
	Budget port.TokenBudget
	// MCP reaches the MCP servers accounts connect; the zero MCP reaches
	// none.
	MCP MCP
	// Speech is the deployment's speech endpoint, which every voice use case
	// needs; nil offers no voice.
	Speech port.Speech
	// Realtime is the deployment's realtime model, which a realtime
	// conversation needs besides Speech; nil offers none.
	Realtime port.Realtime
	// Channels connects the bots' channels and meetings; the zero Channels
	// connects none.
	Channels Channels
	// Notices escalates the attentions the bots raise by Web Push and
	// email; the zero Notices sends neither.
	Notices Notices
	// VaultIdentity is the server's identity, from its configuration, which
	// wraps every account's vault key. Nil leaves out the vault, whose use
	// cases then fail with ErrUnavailable, and sealed checkpoints, so a
	// server with a computer host needs it.
	VaultIdentity *age.HybridIdentity
	// SSO reaches the providers teams sign in with; the zero SSO reaches
	// none.
	SSO SSO
	// Telemetry is the operator's collector, which ExportTelemetry sends
	// the audit log and Action Recording to; nil exports nothing.
	Telemetry port.TelemetryExporter
}

var (
	_ port.Bots      = (*App)(nil)
	_ port.Chat      = (*App)(nil)
	_ port.Approvals = (*App)(nil)
	_ port.Models    = (*App)(nil)
	_ port.Images    = (*App)(nil)
)

// agent runs the bots: their use cases, and one runner for each task that
// has not ended, which this process alone drives.
type agent struct {
	repo      port.Repo
	computers *computers
	model     port.Model
	// reviewModel is Agent.ReviewModel.
	reviewModel port.ModelRef
	media       port.Media
	web         port.Web
	mail        port.Mail
	browsers    port.BrowserDialer
	budget      port.TokenBudget
	mcp         mcpLink
	speech      port.Speech
	realtime    port.Realtime
	ch          Channels
	notices     *notices
	keys        keyring
	// digestKey keys the CallDigest of every frozen call. A digest binds a
	// card only for the life of the process that raised it, so a key of its
	// own per process is enough.
	digestKey []byte
	// bell rings after each commit of a bot's events, for WatchBot.
	bell *bell
	// watch runs the routines' triggers.
	watch *triggerScheduler
	// listen runs the channels' listeners.
	listen *listeners

	// work tracks every runner, so a shutdown can wait for the last. A
	// runner starts only under mu while closing is false.
	work sync.WaitGroup

	mu sync.Mutex
	// +checklocks:mu
	runners map[port.BotID]*runner
	// +checklocks:mu
	closing bool
	// spending holds each account's spending slot (see runner.reserve).
	// +checklocks:mu
	spending map[port.AccountID]*semaphore.Weighted
	// extra holds tools beyond the built-in ones, which only tests add, to
	// drive the approvals with a tool of any effect.
	// +checklocks:mu
	extra []tool
}

func newAgent(repo port.Repo, c *computers, ag Agent) (*agent, error) {
	if err := ag.Budget.Validate(); err != nil {
		return nil, fmt.Errorf("agent: %w", err)
	}

	if ag.Realtime != nil && ag.Speech == nil {
		return nil, errors.New("agent: a realtime model needs a speech endpoint, which dictation and voice memos use")
	}

	if ag.ReviewModel != (port.ModelRef{}) && (ag.Model == nil || !slices.Contains(ag.Model.Offered(), ag.ReviewModel)) {
		return nil, fmt.Errorf("agent: Auto Review's model %s/%s is not offered", ag.ReviewModel.Provider, ag.ReviewModel.ID)
	}

	n, err := newNotices(ag.Notices)
	if err != nil {
		return nil, fmt.Errorf("agent: %w", err)
	}

	a := &agent{
		repo:        repo,
		notices:     n,
		computers:   c,
		model:       ag.Model,
		reviewModel: ag.ReviewModel,
		media:       ag.Media,
		web:         ag.Web,
		mail:        ag.Mail,
		browsers:    ag.Browsers,
		budget:      ag.Budget,
		mcp:         mcpLink{MCP: ag.MCP},
		ch:          ag.Channels,
		speech:      ag.Speech,
		realtime:    ag.Realtime,
		keys:        keyring{server: ag.VaultIdentity, deployment: ag.Channels.Secrets},
		digestKey:   []byte(rand.Text()),
		bell:        newBell(),
		runners:     map[port.BotID]*runner{},
		spending:    map[port.AccountID]*semaphore.Weighted{},
	}
	a.watch = newTriggerScheduler(a, ag.Scheduler)
	a.listen = newListeners(a)

	return a, nil
}

// spendingSlot returns account's spending slot, which one model call of the
// account's tasks holds at a time.
func (a *agent) spendingSlot(account port.AccountID) *semaphore.Weighted {
	a.mu.Lock()
	defer a.mu.Unlock()

	slot, ok := a.spending[account]
	if !ok {
		slot = semaphore.NewWeighted(1)
		a.spending[account] = slot
	}

	return slot
}

func botStream(id port.BotID) string { return "bot/" + string(id) }

// tx runs fn as repo.Tx does and rings the bell once it commits.
func (a *agent) tx(ctx context.Context, fn func(ctx context.Context, tx port.RepoTx) error) error {
	if err := a.repo.Tx(ctx, fn); err != nil {
		return err
	}

	a.bell.ring()

	return nil
}

// offered reports whether the deployment offers model.
func (a *agent) offered(model port.ModelRef) bool {
	return a.model != nil && slices.Contains(a.model.Offered(), model)
}

// ownedBot returns p's bot id, and fails with ErrNotFound for another
// account's, so bot IDs reveal nothing.
func ownedBot(ctx context.Context, tx port.RepoTx, p port.Principal, id port.BotID) (port.Bot, error) {
	b, err := tx.Bot(ctx, id)
	if err != nil {
		return port.Bot{}, err
	}

	if b.Owner != p.Account.ID {
		return port.Bot{}, fmt.Errorf("bot %s: %w", id, port.ErrNotFound)
	}

	return b, nil
}

// ownedTask returns p's task id with its bot, and fails as ownedBot does.
func ownedTask(ctx context.Context, tx port.RepoTx, p port.Principal, id port.TaskID) (port.TaskRecord, port.Bot, error) {
	rec, err := tx.Task(ctx, id)
	if err != nil {
		return port.TaskRecord{}, port.Bot{}, err
	}

	b, err := ownedBot(ctx, tx, p, rec.Bot)
	if err != nil {
		return port.TaskRecord{}, port.Bot{}, fmt.Errorf("task %s: %w", id, port.ErrNotFound)
	}

	return rec, b, nil
}

// shutdown refuses new runners, stops every runner without ending its task,
// and waits for them. A task left open goes on when its bot is next used.
func (a *agent) shutdown(ctx context.Context) error {
	a.mu.Lock()
	a.closing = true
	runners := make([]*runner, 0, len(a.runners))
	for _, r := range a.runners {
		runners = append(runners, r)
	}
	a.mu.Unlock()

	for _, r := range runners {
		r.cancel(errShuttingDown)
	}

	for _, r := range runners {
		if err := r.wait(ctx); err != nil {
			return fmt.Errorf("stop the bots' tasks: %w", err)
		}
	}

	// Every runner has closed its done, so this waits only for their
	// last return.
	a.work.Wait()

	return nil
}

// ResumeTasks starts a runner for every task that had not ended when the
// server last stopped, so each goes on from where storage left it without
// waiting for its bot's next message, and returns once each has settled
// what the stop cut short. A server calls it once storage is migrated,
// before it serves and before StartEscalation.
func (a *App) ResumeTasks(ctx context.Context) error {
	var open []port.TaskRecord

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		open, err = tx.OpenTasks(ctx)

		return err
	})
	if err != nil {
		return fmt.Errorf("resume tasks: %w", err)
	}

	for _, rec := range open {
		if err := a.start(ctx, rec.Bot, rec.ID); err != nil {
			return fmt.Errorf("resume task %s: %w", rec.ID, err)
		}
	}

	for _, rec := range open {
		if err := a.settled(ctx, rec.Bot); err != nil {
			return fmt.Errorf("resume task %s: %w", rec.ID, err)
		}
	}

	return nil
}

// settled waits until bot's runner has settled what the restart cut short,
// its cards, forms and questions with their attentions, so the escalator a
// server starts next finds them ended rather than due.
func (a *agent) settled(ctx context.Context, bot port.BotID) error {
	a.mu.Lock()
	r, ok := a.runners[bot]
	a.mu.Unlock()

	if !ok {
		return nil
	}

	select {
	case <-r.resumed:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// Shutdown stops the routines' scheduler, the channels' listeners and the
// escalation of attentions, so no trigger fires, no message comes in and no
// notice goes out after it, then the bots' runners, then hibernates every
// Ready computer as computers.Shutdown does.
func (a *App) Shutdown(ctx context.Context) error {
	return errors.Join(a.watch.stop(ctx), a.listen.stop(ctx), a.notices.stopEscalation(ctx), a.agent.shutdown(ctx), a.computers.Shutdown(ctx))
}

// bell wakes every waiter at once each time it rings.
type bell struct {
	mu sync.Mutex
	// +checklocks:mu
	ch chan struct{}
}

func newBell() *bell { return &bell{ch: make(chan struct{})} }

// wait returns a channel that is closed at the next ring.
func (b *bell) wait() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.ch
}

func (b *bell) ring() {
	b.mu.Lock()
	defer b.mu.Unlock()

	close(b.ch)
	b.ch = make(chan struct{})
}
