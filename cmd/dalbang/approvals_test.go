package main

import (
	"context"
	"log/slog"
	nethttp "net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/computer"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/out/rfb"
	"gosuda.org/dalbang/internal/port"
)

// reviewModel is the model a server under test names for Auto Review, which
// the scripted model offers beside scriptedModel.
var reviewModel = port.ModelRef{Provider: port.ProviderAnthropic, ID: "claude-review"}

// askReview is Auto Review's ask, for a call the person should decide.
var askReview = model.Text(`{"verdict":"ask","reason":"It reads a shop page the task did not name."}`)

// TestApprovals_endToEnd drives the decision table through serve's wiring
// and the HTTP API, as a client does. A gated shell command raises a card
// that Auto Review never saw, and runs only after the person's allow_once.
// A fetch no rule covers goes to Auto Review, whose ask puts its verdict and
// an always_allow offer on the card; always_allow saves the rule, and the
// next matching call, from a bot that read nothing yet, runs on that rule
// without a card although Auto Review asks again. Every review goes to the
// model the server names for Auto Review.
func TestApprovals_endToEnd(t *testing.T) {
	commands := &commandLog{}
	web := &recordingWeb{}
	// No web search: a turn that searches the web read outside content, so
	// each external call of it asks and offers no always_allow.
	m := model.New(port.ModelCapabilities{}, scriptedModel, reviewModel)

	s := startInProcess(t, t.TempDir(), app.Computers{Host: computer.NewHost(testDesktop(), commands.exec), Screens: rfb.Dialer{}},
		func(blobs port.BlobStore, logger *slog.Logger) (app.Agent, error) {
			ag, err := config{}.agent(blobs, logger)
			ag.Model, ag.Web, ag.ReviewModel = m, web, reviewModel

			return ag, err
		})
	_, ada := s.claim(t)

	m.Script(model.Calls(model.Call("call-push", "shell", map[string]string{"command": "git push origin main"})), model.Text("Pushed."))
	card := s.decideOnly(t, ada, "Push my work", func(card port.ApprovalCard) decisionBody {
		if card.Call != "call-push" || card.Review != nil || card.Scope != nil {
			t.Errorf("the push's card %+v, want one for call-push that Auto Review never saw and that offers no always_allow", card)
		}

		if commands.ran("git push") {
			t.Error("the gated command ran before its card was decided")
		}

		return decisionBody{Verdict: port.VerdictAllowOnce}
	})
	if !commands.ran("git push") {
		t.Errorf("the push did not run after allow_once on card %s", card.ID)
	}

	m.Script(fetchCall("call-cart", "https://shop.example.com/cart"), askReview, model.Text("Checked."))
	card = s.decideOnly(t, ada, "Check my cart", func(card port.ApprovalCard) decisionBody {
		want := port.RuleScope{Tool: "fetch", Target: port.TargetPattern{Kind: port.TargetDomain, Value: "shop.example.com"}}
		if card.Review == nil || card.Review.Verdict != port.ReviewAsk || card.Scope == nil || card.Scope.Tool != want.Tool || card.Scope.Target != want.Target {
			t.Fatalf("the fetch's card %+v, want Auto Review's ask and an always_allow offer of %+v", card, want)
		}

		return decisionBody{Verdict: port.VerdictAlwaysAllow, Scope: card.Scope}
	})

	if !hasAccountRule(t, s, ada, *card.Scope) {
		t.Fatalf("GET /v1/rules holds no Allow rule of %+v after always_allow", *card.Scope)
	}

	m.Script(fetchCall("call-orders", "https://shop.example.com/orders"), askReview, model.Text("Checked again."))

	bot := s.createBot(t, ada)
	events := watchBot(t, s, bot, ada)
	task := s.post(t, ada, bot, "Check my orders")
	seen := events.until(t, func(e eventFrame) bool { return isTaskEnd(t, e, task) })

	if slices.ContainsFunc(seen, func(e eventFrame) bool { return e.Kind == port.KindApprovalRequested }) || callStatus(t, seen, "call-orders") != port.CallSucceeded {
		t.Errorf("the next fetch of shop.example.com ended %q, want it run on the saved rule without a card", callStatus(t, seen, "call-orders"))
	}

	if got, want := web.fetched(), []string{"https://shop.example.com/cart", "https://shop.example.com/orders"}; !slices.Equal(got, want) {
		t.Errorf("the web fetched %v, want %v", got, want)
	}

	wantReviewsOn(t, m.Requests(), reviewModel, 2)
}

// decisionBody is the body of POST /v1/approvals/{id}/decision.
type decisionBody struct {
	Verdict port.Verdict    `json:"verdict"`
	Scope   *port.RuleScope `json:"scope,omitempty"`
}

// decideOnly posts text to a new bot of session's, waits for the one card
// its task raises, sends the decision decide makes of it, and returns the
// card once the task has ended with its call succeeded.
func (s *inProcess) decideOnly(t *testing.T, session sessionBody, text string, decide func(port.ApprovalCard) decisionBody) port.ApprovalCard {
	t.Helper()

	bot := s.createBot(t, session)
	events := watchBot(t, s, bot, session)
	task := s.post(t, session, bot, text)

	seen := events.until(t, func(e eventFrame) bool { return e.Kind == port.KindApprovalRequested || isTaskEnd(t, e, task) })
	if last := seen[len(seen)-1]; last.Kind != port.KindApprovalRequested {
		t.Fatalf("the task %q ended without a card", text)
	}

	card := decodePayload[port.ApprovalCard](t, seen[len(seen)-1])
	decision := decide(card)

	s.expect(t, post("/v1/approvals/"+string(card.ID)+"/decision", decision).as(session.AccessToken), nethttp.StatusNoContent)

	seen = append(seen, events.until(t, func(e eventFrame) bool { return isTaskEnd(t, e, task) })...)
	if got := callStatus(t, seen, card.Call); got != port.CallSucceeded {
		t.Errorf("call %s ended %q after %s, want succeeded", card.Call, got, decision.Verdict)
	}

	return card
}

// hasAccountRule reports whether GET /v1/rules lists an Allow rule of
// session's own of scope.
func hasAccountRule(t *testing.T, s *inProcess, session sessionBody, scope port.RuleScope) bool {
	t.Helper()

	type ruleBody struct {
		Kind    port.RuleKind  `json:"kind"`
		Scope   port.RuleScope `json:"scope"`
		Builtin bool           `json:"builtin"`
	}

	rules := decodeAnswer[struct{ Rules []ruleBody }](t, s.expect(t, get("/v1/rules").as(session.AccessToken), nethttp.StatusOK))

	return slices.Contains(rules.Rules, ruleBody{Kind: port.RuleAllow, Scope: scope})
}

// wantReviewsOn checks that want of reqs were Auto Reviews, the requests
// that offer nothing to call, and that each went to model.
func wantReviewsOn(t *testing.T, reqs []port.ModelRequest, model port.ModelRef, want int) {
	t.Helper()

	reviews := slices.DeleteFunc(slices.Clone(reqs), func(r port.ModelRequest) bool { return len(r.Tools) > 0 })
	if len(reviews) != want || slices.ContainsFunc(reviews, func(r port.ModelRequest) bool { return r.Model != model }) {
		t.Errorf("%d Auto Reviews, want %d, each to %v", len(reviews), want, model)
	}
}

// TestApprovals_chatCardWaits: a card a chat message raised carries an
// expires_at 30 days on and waits for its person: past the 30 minutes a
// background card lapses in, it is undecided and its call has not run, and
// the person's allow_once then runs it. It runs serve's wiring in a synctest
// bubble, without sockets, so the wait takes no real time.
func TestApprovals_chatCardWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		web := &recordingWeb{}
		m := scripted()
		srv, _ := openInBubble(t, bubbleConfig(t), func(blobs port.BlobStore, logger *slog.Logger) (app.Agent, error) {
			ag, err := config{}.agent(blobs, logger)
			ag.Model, ag.Web = m, web

			return ag, err
		})

		h := &recordingAPI{t: t, handler: srv.handler}
		ada := h.claim(srv)
		bot := decodeAnswer[botBody](t, h.send(post("/v1/bots", botSettingsBody{Name: "Dal", Model: scriptedModel, Instructions: "Help Ada."}).as(ada.AccessToken), nethttp.StatusCreated)).ID

		m.Script(fetchCall("call-cart", "https://shop.example.com/cart"), askReview, model.Text("Checked the cart."))
		h.send(post("/v1/bots/"+string(bot)+"/messages", map[string]string{"text": "Check my cart"}).as(ada.AccessToken), nethttp.StatusCreated)
		synctest.Wait()

		cards := storedPayloads[port.ApprovalCard](t, srv, port.KindApprovalRequested)
		if want := time.Now().Add(30 * 24 * time.Hour); len(cards) != 1 || !cards[0].ExpiresAt.Equal(want) {
			t.Fatalf("cards %+v, want one that lapses at %v", cards, want)
		}

		time.Sleep(45 * time.Minute)
		synctest.Wait()

		if decided := storedPayloads[port.ApprovalDecided](t, srv, port.KindApprovalDecided); len(decided) != 0 || len(web.fetched()) != 0 {
			t.Fatalf("45 minutes later: decisions %+v, fetched %v; want the card undecided and nothing fetched", decided, web.fetched())
		}

		h.send(post("/v1/approvals/"+string(cards[0].ID)+"/decision", decisionBody{Verdict: port.VerdictAllowOnce}).as(ada.AccessToken), nethttp.StatusNoContent)
		synctest.Wait()

		if fetched := web.fetched(); len(fetched) != 1 {
			t.Errorf("after the allow the web fetched %v, want the cart", fetched)
		}

		if said := storedPayloads[port.MessagePosted](t, srv, port.KindMessagePosted); said[len(said)-1].Text != "Checked the cart." {
			t.Errorf("the bot said %+v last, want its answer after the fetch", said[len(said)-1])
		}
	})
}

// bubbleConfig is the config of a server in a synctest bubble: a data
// directory of the test's own and a vault identity.
func bubbleConfig(t *testing.T) config {
	t.Helper()

	cfg := config{DataDir: t.TempDir()}
	cfg.Vault.identity = testVaultIdentity(t)

	return cfg
}

// openInBubble opens serve's wiring on cfg with the agent that agent
// builds, without computers or sockets, and starts it as run does before
// it serves. stop closes it as a server stop does; the test's end stops it
// unless the test did.
func openInBubble(t *testing.T, cfg config, agent agentFor) (srv *server, stop func()) {
	t.Helper()

	srv, err := openServer(cfg, app.Computers{}, agent, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	stop = sync.OnceFunc(func() {
		if err := srv.close(context.Background()); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	t.Cleanup(stop)

	if err := srv.start(t.Context()); err != nil {
		t.Fatal(err)
	}

	return srv, stop
}

// claim claims srv's instance through the API and returns the admin's
// session.
func (a *recordingAPI) claim(srv *server) sessionBody {
	a.t.Helper()

	token, err := srv.app.IssueSetupToken(a.t.Context())
	if err != nil {
		a.t.Fatal(err)
	}

	return a.session(post("/v1/setup", setupBody{Token: token, Email: "ada@example.com", Name: "Ada", Password: a.fresh()}), nethttp.StatusCreated)
}

// storedPayloads returns the payloads of every event of kind in srv's log.
func storedPayloads[P any](t *testing.T, srv *server, kind port.EventKind) []P {
	t.Helper()

	var events []port.Event

	err := srv.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error

		events, err = tx.Events(ctx, 0, 1000)

		return err
	})
	if err != nil {
		t.Fatalf("read the event log: %v", err)
	}

	return payloads[P](t, events, kind)
}

func fetchCall(id port.ToolCallID, url string) model.Answer {
	return model.Calls(model.Call(id, "fetch", map[string]string{"url": url}))
}

// commandLog is a computer's shell, which runs every command and keeps its
// arguments.
type commandLog struct {
	mu sync.Mutex
	// +checklocks:mu
	argv []string
}

func (c *commandLog) exec(_ context.Context, spec port.ExecSpec) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.argv = append(c.argv, strings.Join(spec.Argv, " "))

	return 0, nil
}

// ran reports whether a command holding text ran.
func (c *commandLog) ran(text string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.ContainsFunc(c.argv, func(a string) bool { return strings.Contains(a, text) })
}

// recordingWeb is the fetch tool's web: every page is a short shop page,
// and it keeps each URL fetched.
type recordingWeb struct {
	mu sync.Mutex
	// +checklocks:mu
	urls []string
}

func (w *recordingWeb) Fetch(_ context.Context, url string) (port.WebPage, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.urls = append(w.urls, url)

	return port.WebPage{URL: url, Title: "Shop", Markdown: "Two items."}, nil
}

func (w *recordingWeb) fetched() []string {
	w.mu.Lock()
	defer w.mu.Unlock()

	return slices.Clone(w.urls)
}
