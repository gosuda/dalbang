package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"sync"

	"gosuda.org/dalbang/internal/port"
)

// Agent is what the app runs bots with. Each nil field leaves out what it
// serves, so a server without a model offers none and creates no bot.
type Agent struct {
	// Model answers the bots' requests; nil offers no model.
	Model port.Model
	// Media backs the media tools; nil offers none.
	Media port.Media
	// Web backs the fetch tool; nil offers none.
	Web Web
	// Browsers backs the browser tool; nil offers none.
	Browsers port.BrowserDialer
	// Budget bounds each account's tokens a month; 0 means none.
	Budget port.TokenBudget
}

// Web fetches pages from the server for the fetch tool, implemented by
// internal/app/fetch. It reaches only public addresses: one that is not,
// before or after a redirect, fails with an *InvalidError for the field
// url, as does a page it cannot read. A server that cannot be reached or
// answers with an error status fails with an error wrapping
// port.ErrUnavailable.
type Web interface {
	Fetch(ctx context.Context, url string) (WebPage, error)
}

// WebPage is a fetched page. Everything in it comes from the page.
type WebPage struct {
	// URL is where redirects took the request.
	URL      string
	Title    port.UntrustedText
	Markdown port.UntrustedText
	// Truncated marks a page cut at a size cap.
	Truncated bool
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
	media     port.Media
	web       Web
	browsers  port.BrowserDialer
	budget    port.TokenBudget
	// digestKey keys the CallDigest of every frozen call. A digest binds a
	// card only for the life of the process that raised it, so a key of its
	// own per process is enough.
	digestKey []byte
	// bell rings after each commit of a bot's events, for WatchBot.
	bell *bell

	// work tracks every runner, so a shutdown can wait for the last. A
	// runner starts only under mu while closing is false.
	work sync.WaitGroup

	mu sync.Mutex
	// +checklocks:mu
	runners map[port.BotID]*runner
	// +checklocks:mu
	closing bool
	// extra holds tools beyond the built-in ones. No Wave 3 tool is gated,
	// so only tests add one, to drive the approvals.
	// +checklocks:mu
	extra []tool
}

func newAgent(repo port.Repo, c *computers, ag Agent) (*agent, error) {
	if err := ag.Budget.Validate(); err != nil {
		return nil, fmt.Errorf("agent: %w", err)
	}

	return &agent{
		repo:      repo,
		computers: c,
		model:     ag.Model,
		media:     ag.Media,
		web:       ag.Web,
		browsers:  ag.Browsers,
		budget:    ag.Budget,
		digestKey: []byte(rand.Text()),
		bell:      newBell(),
		runners:   map[port.BotID]*runner{},
	}, nil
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

// Shutdown stops the bots' runners, then hibernates every Ready computer
// as computers.Shutdown does.
func (a *App) Shutdown(ctx context.Context) error {
	return errors.Join(a.agent.shutdown(ctx), a.computers.Shutdown(ctx))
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
