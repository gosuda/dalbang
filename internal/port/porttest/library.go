package porttest

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// libraryChecks are the contracts of the stores skills, MCP servers and
// pages live in.
var libraryChecks = []check{
	{"SkillRoundTrip", checkSkillRoundTrip},
	{"SkillNamesUniquePerOwner", checkSkillNamesUniquePerOwner},
	{"MCPServerRoundTrip", checkMCPServerRoundTrip},
	{"MCPServerRefusesInvalid", checkMCPServerRefusesInvalid},
	{"MCPSignInTakenOnce", checkMCPSignInTakenOnce},
	{"MCPLandingParkedAndTakenOnce", checkMCPLandingParkedAndTakenOnce},
	{"PageRoundTrip", checkPageRoundTrip},
	{"PagesOfOwnersBots", checkPagesOfOwnersBots},
}

func newSkill(id port.SkillID, owner port.AccountID, name port.SkillName) port.Skill {
	return port.Skill{
		ID: id, Owner: owner, Name: name, Description: "Use when asked for the weekly report.",
		Instructions: "# Weekly report\n\nList what shipped.",
		Files:        []port.SkillFile{{Path: "templates/report.md", Blob: port.BlobRefOf([]byte(id)), Bytes: 120}},
		CreatedAt:    created, UpdatedAt: created,
	}
}

func createSkill(s port.Skill) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.CreateSkill(ctx, s) }
}

func updateSkill(s port.Skill) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.UpdateSkill(ctx, s) }
}

func skillOf(id port.SkillID) func(ctx context.Context, tx port.RepoTx) (port.Skill, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.Skill, error) { return tx.Skill(ctx, id) }
}

func skillsOf(owner port.AccountID) func(ctx context.Context, tx port.RepoTx) ([]port.Skill, error) {
	return func(ctx context.Context, tx port.RepoTx) ([]port.Skill, error) { return tx.Skills(ctx, owner) }
}

// checkSkillRoundTrip: a skill comes back whole, files and team included;
// a taken ID conflicts, a missing one is not found; one of a missing account,
// a bad name or a bad file path is refused; an update keeps owner and
// CreatedAt; a deleted skill is gone.
func checkSkillRoundTrip(t *testing.T, repo port.Repo) {
	owner := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	s := newSkill("skill-1", owner, "weekly-report")
	commit(t, repo, createSkill(s))

	deepEqual(t, "skill", read(t, repo, skillOf(s.ID)), s)
	failsWith(t, repo, port.ErrConflict, createSkill(s))
	failsWith(t, repo, port.ErrNotFound, onlyErr(skillOf("skill-missing")))
	refused(t, repo, "CreateSkill for a missing account", createSkill(newSkill("skill-2", "acc-missing", "other")))
	refused(t, repo, "CreateSkill with a bad name", createSkill(newSkill("skill-3", owner, "Weekly Report")))

	escaping := newSkill("skill-4", owner, "escaping")
	escaping.Files[0].Path = "../.bashrc"
	refused(t, repo, "CreateSkill with a file outside the skill", createSkill(escaping))

	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.CreateTeam(ctx, newTeam("team-1"), owner) })

	next := s
	next.Owner, next.CreatedAt = "acc-x", created.Add(time.Hour)
	next.Name, next.Description, next.Files, next.Team, next.UpdatedAt = "monthly-report", "Use monthly.", nil, "team-1", created.Add(time.Minute)
	commit(t, repo, updateSkill(next))

	want := next
	want.Owner, want.CreatedAt = s.Owner, s.CreatedAt
	deepEqual(t, "updated skill", read(t, repo, skillOf(s.ID)), want)

	deleteSkill := func(ctx context.Context, tx port.RepoTx) error { return tx.DeleteSkill(ctx, s.ID) }
	commit(t, repo, deleteSkill)
	failsWith(t, repo, port.ErrNotFound, onlyErr(skillOf(s.ID)))
	failsWith(t, repo, port.ErrNotFound, deleteSkill)
	failsWith(t, repo, port.ErrNotFound, updateSkill(next))
}

// checkSkillNamesUniquePerOwner: one owner's names are unique on create
// and update, another owner may reuse one, and a list comes by name.
func checkSkillNamesUniquePerOwner(t *testing.T, repo port.Repo) {
	ada := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	bob := addAccount(t, repo, "acc-bob", "bob@example.com").ID
	b := newSkill("skill-1", ada, "b-skill")
	a := newSkill("skill-2", ada, "a-skill")

	for _, s := range []port.Skill{b, a, newSkill("skill-3", bob, "b-skill")} {
		commit(t, repo, createSkill(s))
	}

	failsWith(t, repo, port.ErrConflict, createSkill(newSkill("skill-4", ada, "a-skill")))

	renamed := b
	renamed.Name = a.Name
	failsWith(t, repo, port.ErrConflict, updateSkill(renamed))
	deepEqual(t, "skills of ada", read(t, repo, skillsOf(ada)), []port.Skill{a, b})
	deepEqual(t, "skills of an owner with none", len(read(t, repo, skillsOf("acc-none"))), 0)
}

// mcpSchema is compact JSON, as a store may compact what it keeps.
var mcpSchema = json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}}}`)

func newMCPServer(id port.MCPServerID, owner port.AccountID, name port.MCPServerName) port.MCPServerRecord {
	transport := port.MCPTransport{Kind: port.TransportStreamableHTTP, URL: "https://mcp.example.com/mcp"}
	hints := port.MCPToolHints{ReadOnly: true, OpenWorld: true}

	return port.MCPServerRecord{
		Owner: owner,
		Server: port.MCPServer{
			ID: id, Name: name, Transport: transport, Auth: port.MCPAuth{Kind: port.AuthOAuth, Scopes: []string{"repo:read"}},
			Enabled: true, State: port.MCPReady,
			Tools: []port.MCPTool{{
				Name: "search", Description: "Search issues.", InputSchema: mcpSchema, Hints: hints, Effect: port.MCPToolEffect,
			}},
			CreatedAt: created, UpdatedAt: created,
		},
		OAuth: &port.MCPOAuthGrant{
			Issuer: "https://auth.example.com", ClientID: "client-1", RedirectURI: "https://dalbang.example.com/v1/mcp/oauth/callback",
			ClientSecret: sealed(), Tokens: sealed(),
		},
	}
}

func createMCP(rec port.MCPServerRecord) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.CreateMCPServer(ctx, rec) }
}

func updateMCP(rec port.MCPServerRecord) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.UpdateMCPServer(ctx, rec) }
}

func mcpOf(id port.MCPServerID) func(ctx context.Context, tx port.RepoTx) (port.MCPServerRecord, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.MCPServerRecord, error) { return tx.MCPServer(ctx, id) }
}

// checkMCPServerRoundTrip: a server comes back whole, tools and sealed
// grant included; names are unique per owner and list by name; an update
// keeps owner and CreatedAt and may drop the grant; a deleted server is
// gone.
func checkMCPServerRoundTrip(t *testing.T, repo port.Repo) {
	ada := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	bob := addAccount(t, repo, "acc-bob", "bob@example.com").ID
	rec := newMCPServer("mcp-1", ada, "zeta")
	commit(t, repo, createMCP(rec))
	commit(t, repo, createMCP(newMCPServer("mcp-2", bob, "zeta")))

	alpha := newMCPServer("mcp-3", ada, "alpha")
	alpha.OAuth = nil
	alpha.Server.Auth = port.MCPAuth{Kind: port.AuthNone}
	commit(t, repo, createMCP(alpha))

	deepEqual(t, "server", read(t, repo, mcpOf(rec.Server.ID)), rec)
	failsWith(t, repo, port.ErrConflict, createMCP(rec))
	failsWith(t, repo, port.ErrConflict, createMCP(newMCPServer("mcp-4", ada, "zeta")))
	failsWith(t, repo, port.ErrNotFound, onlyErr(mcpOf("mcp-missing")))
	deepEqual(t, "servers of ada", read(t, repo, func(ctx context.Context, tx port.RepoTx) ([]port.MCPServerRecord, error) {
		return tx.MCPServers(ctx, ada)
	}), []port.MCPServerRecord{alpha, rec})

	next := rec
	next.Owner, next.OAuth = "acc-x", nil
	next.Server.CreatedAt, next.Server.UpdatedAt = created.Add(time.Hour), created.Add(time.Minute)
	next.Server.Auth, next.Server.State, next.Server.Problem = port.MCPAuth{Kind: port.AuthNone}, port.MCPFailed, "the server answered 502"
	commit(t, repo, updateMCP(next))

	want := next
	want.Owner, want.Server.CreatedAt = rec.Owner, rec.Server.CreatedAt
	deepEqual(t, "updated server", read(t, repo, mcpOf(rec.Server.ID)), want)

	renamed := alpha
	renamed.Server.Name = "zeta"
	failsWith(t, repo, port.ErrConflict, updateMCP(renamed))

	deleteMCP := func(ctx context.Context, tx port.RepoTx) error { return tx.DeleteMCPServer(ctx, rec.Server.ID) }
	commit(t, repo, deleteMCP)
	failsWith(t, repo, port.ErrNotFound, onlyErr(mcpOf(rec.Server.ID)))
	failsWith(t, repo, port.ErrNotFound, deleteMCP)
	failsWith(t, repo, port.ErrNotFound, updateMCP(rec))
}

// checkMCPServerRefusesInvalid: storage refuses a server of a missing
// account, one that fails Check, and a grant holding plaintext.
func checkMCPServerRefusesInvalid(t *testing.T, repo port.Repo) {
	ada := addAccount(t, repo, "acc-ada", "ada@example.com").ID

	cases := map[string]func(rec *port.MCPServerRecord){
		"a missing account":     func(rec *port.MCPServerRecord) { rec.Owner = "acc-missing" },
		"a lowered tool effect": func(rec *port.MCPServerRecord) { rec.Server.Tools[0].Effect = port.EffectRead },
		"a failure with no problem": func(rec *port.MCPServerRecord) {
			rec.Server.State = port.MCPFailed
		},
		"plaintext tokens": func(rec *port.MCPServerRecord) { rec.OAuth.Tokens = port.Sealed("access-token-in-the-clear") },
		"a plaintext client secret": func(rec *port.MCPServerRecord) {
			rec.OAuth.ClientSecret = port.Sealed("client-secret-in-the-clear")
		},
		"an http URL": func(rec *port.MCPServerRecord) { rec.Server.Transport.URL = "http://mcp.example.com/mcp" },
	}

	for what, mutate := range cases {
		rec := newMCPServer("mcp-1", ada, "github")
		mutate(&rec)
		refused(t, repo, "CreateMCPServer with "+what, createMCP(rec))
	}

	failsWith(t, repo, port.ErrNotFound, onlyErr(mcpOf("mcp-1")))
}

func newSignIn(server port.MCPServerID) port.MCPSignIn {
	return port.MCPSignIn{
		StateHash: newHash(), Server: server, Verifier: sealed(), Return: port.MCPReturnWeb,
		RedirectURI: "https://dalbang.example.com/v1/mcp/oauth/callback", ExpiresAt: created.Add(10 * time.Minute),
	}
}

func takeSignIn(h port.TokenHash) func(ctx context.Context, tx port.RepoTx) (port.MCPSignIn, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.MCPSignIn, error) { return tx.TakeMCPSignIn(ctx, h) }
}

// checkMCPSignInTakenOnce: a sign-in is taken once, with the return it
// started with; a taken state hash conflicts; a plaintext verifier, a return
// that is none of web and app, or a missing server is refused; deleting the
// server deletes its sign-ins.
func checkMCPSignInTakenOnce(t *testing.T, repo port.Repo) {
	ada := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	rec := newMCPServer("mcp-1", ada, "github")
	commit(t, repo, createMCP(rec))

	s := newSignIn(rec.Server.ID)
	createSignIn := func(s port.MCPSignIn) txFunc {
		return func(ctx context.Context, tx port.RepoTx) error { return tx.CreateMCPSignIn(ctx, s) }
	}

	commit(t, repo, createSignIn(s))
	failsWith(t, repo, port.ErrConflict, createSignIn(s))

	plain := newSignIn(rec.Server.ID)
	plain.Verifier = port.Sealed("verifier-in-the-clear")
	refused(t, repo, "CreateMCPSignIn with a plaintext verifier", createSignIn(plain))
	refused(t, repo, "CreateMCPSignIn for a missing server", createSignIn(newSignIn("mcp-missing")))

	for _, ret := range []port.MCPReturn{"", "email"} {
		unreturned := newSignIn(rec.Server.ID)
		unreturned.Return = ret
		refused(t, repo, fmt.Sprintf("CreateMCPSignIn with the return %q", ret), createSignIn(unreturned))
	}

	app := newSignIn(rec.Server.ID)
	app.Return = port.MCPReturnApp
	commit(t, repo, createSignIn(app))
	deepEqual(t, "taken sign-in of the app", read(t, repo, takeSignIn(app.StateHash)), app)

	deepEqual(t, "taken sign-in", read(t, repo, takeSignIn(s.StateHash)), s)
	failsWith(t, repo, port.ErrNotFound, onlyErr(takeSignIn(s.StateHash)))

	orphan := newSignIn(rec.Server.ID)
	commit(t, repo, createSignIn(orphan))
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.DeleteMCPServer(ctx, rec.Server.ID) })
	failsWith(t, repo, port.ErrNotFound, onlyErr(takeSignIn(orphan.StateHash)))
}

func newLanding(s port.MCPSignIn) port.MCPLanding {
	return port.MCPLanding{
		StateHash: s.StateHash, Server: s.Server, Verifier: s.Verifier, RedirectURI: s.RedirectURI,
		Code: sealed(), Handoff: newHash(), ExpiresAt: s.ExpiresAt,
	}
}

func parkLanding(l port.MCPLanding) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.ParkMCPLanding(ctx, l) }
}

func takeLanding(h port.TokenHash) func(ctx context.Context, tx port.RepoTx) (port.MCPLanding, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.MCPLanding, error) { return tx.TakeMCPLanding(ctx, h) }
}

// checkMCPLandingParkedAndTakenOnce: a parked landing comes back whole and
// once; a sign-in that has not landed is not a landing, and taking a landing
// leaves its sign-in no landing; a server parks one landing, the newest; a
// plaintext code or verifier, or a missing server, is refused; deleting the
// server deletes its landing.
func checkMCPLandingParkedAndTakenOnce(t *testing.T, repo port.Repo) {
	ada := addAccount(t, repo, "acc-ada", "ada@example.com").ID
	github, linear := newMCPServer("mcp-1", ada, "github"), newMCPServer("mcp-2", ada, "linear")
	commit(t, repo, createMCP(github))
	commit(t, repo, createMCP(linear))

	pending := newSignIn(github.Server.ID)
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.CreateMCPSignIn(ctx, pending) })
	failsWith(t, repo, port.ErrNotFound, onlyErr(takeLanding(pending.StateHash)))
	deepEqual(t, "the sign-in a refused take left", read(t, repo, takeSignIn(pending.StateHash)), pending)

	landing := newLanding(pending)
	commit(t, repo, parkLanding(landing))
	failsWith(t, repo, port.ErrNotFound, onlyErr(takeSignIn(pending.StateHash)))
	deepEqual(t, "taken landing", read(t, repo, takeLanding(landing.StateHash)), landing)
	failsWith(t, repo, port.ErrNotFound, onlyErr(takeLanding(landing.StateHash)))

	first, second := newLanding(newSignIn(github.Server.ID)), newLanding(newSignIn(github.Server.ID))
	other := newLanding(newSignIn(linear.Server.ID))
	commit(t, repo, parkLanding(first))
	commit(t, repo, parkLanding(other))
	commit(t, repo, parkLanding(second))
	failsWith(t, repo, port.ErrNotFound, onlyErr(takeLanding(first.StateHash)))
	deepEqual(t, "the newest landing of a server", read(t, repo, takeLanding(second.StateHash)), second)
	deepEqual(t, "the landing of another server", read(t, repo, takeLanding(other.StateHash)), other)

	plainCode, plainVerifier := newLanding(newSignIn(github.Server.ID)), newLanding(newSignIn(github.Server.ID))
	plainCode.Code = port.Sealed("code-in-the-clear")
	plainVerifier.Verifier = port.Sealed("verifier-in-the-clear")
	refused(t, repo, "ParkMCPLanding with a plaintext code", parkLanding(plainCode))
	refused(t, repo, "ParkMCPLanding with a plaintext verifier", parkLanding(plainVerifier))
	refused(t, repo, "ParkMCPLanding for a missing server", parkLanding(newLanding(newSignIn("mcp-missing"))))

	orphan := newLanding(newSignIn(github.Server.ID))
	commit(t, repo, parkLanding(orphan))
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error { return tx.DeleteMCPServer(ctx, github.Server.ID) })
	failsWith(t, repo, port.ErrNotFound, onlyErr(takeLanding(orphan.StateHash)))
}

func newPage(bot port.BotID, at time.Time) port.Page {
	return port.Page{
		ID: port.NewPageID(), Bot: bot, Title: "Weekly report", Format: port.PageMarkdown,
		Body: "# Shipped\n\n- Routines", Access: port.AccessLink, CreatedAt: at, UpdatedAt: at,
	}
}

func createPage(pg port.Page) txFunc {
	return func(ctx context.Context, tx port.RepoTx) error { return tx.CreatePage(ctx, pg) }
}

func pageOf(id port.PageID) func(ctx context.Context, tx port.RepoTx) (port.Page, error) {
	return func(ctx context.Context, tx port.RepoTx) (port.Page, error) { return tx.Page(ctx, id) }
}

// checkPageRoundTrip: a page comes back whole; a taken ID conflicts, a
// missing one is not found; one of a missing bot, with an ID NewPageID
// does not make, or an unknown access is refused; an update keeps bot and
// CreatedAt; a deleted page is gone.
func checkPageRoundTrip(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	pg := newPage(bot.ID, created)
	commit(t, repo, createPage(pg))

	deepEqual(t, "page", read(t, repo, pageOf(pg.ID)), pg)
	failsWith(t, repo, port.ErrConflict, createPage(pg))
	failsWith(t, repo, port.ErrNotFound, onlyErr(pageOf(port.NewPageID())))
	refused(t, repo, "CreatePage for a missing bot", createPage(newPage("bot-missing", created)))

	guessable := newPage(bot.ID, created)
	guessable.ID = "page-1"
	refused(t, repo, "CreatePage with a guessable ID", createPage(guessable))

	public := newPage(bot.ID, created)
	public.Access = "public"
	refused(t, repo, "CreatePage with an unknown access", createPage(public))

	next := pg
	next.Bot, next.CreatedAt = "bot-x", created.Add(time.Hour)
	next.Title, next.Format, next.Body, next.Access, next.UpdatedAt = "Report", port.PageHTML, "<h1>Shipped</h1>", port.AccessPrivate, created.Add(time.Minute)
	updatePage := func(pg port.Page) txFunc {
		return func(ctx context.Context, tx port.RepoTx) error { return tx.UpdatePage(ctx, pg) }
	}
	commit(t, repo, updatePage(next))

	want := next
	want.Bot, want.CreatedAt = pg.Bot, pg.CreatedAt
	deepEqual(t, "updated page", read(t, repo, pageOf(pg.ID)), want)

	deletePage := func(ctx context.Context, tx port.RepoTx) error { return tx.DeletePage(ctx, pg.ID) }
	commit(t, repo, deletePage)
	failsWith(t, repo, port.ErrNotFound, onlyErr(pageOf(pg.ID)))
	failsWith(t, repo, port.ErrNotFound, deletePage)
	failsWith(t, repo, port.ErrNotFound, updatePage(next))
}

// checkPagesOfOwnersBots: an owner's pages, of all their bots, come oldest
// first, ties by ID's byte order; another owner's do not.
func checkPagesOfOwnersBots(t *testing.T, repo port.Repo) {
	bot := addBot(t, repo)
	second := newBot("bot-2", bot.Owner, created)
	stranger := newBot("bot-3", addAccount(t, repo, "acc-grace", "grace@example.com").ID, created)
	commit(t, repo, createBot(second))
	commit(t, repo, createBot(stranger))

	late := newPage(bot.ID, created.Add(time.Nanosecond).In(time.FixedZone("KST", 9*60*60)))
	tieA, tieB := newPage(second.ID, created), newPage(bot.ID, created)
	if tieB.ID < tieA.ID {
		tieA, tieB = tieB, tieA
	}

	for _, pg := range []port.Page{late, tieB, newPage(stranger.ID, created.Add(-time.Hour)), tieA} {
		commit(t, repo, createPage(pg))
	}

	got := read(t, repo, func(ctx context.Context, tx port.RepoTx) ([]port.Page, error) { return tx.Pages(ctx, bot.Owner) })
	deepEqual(t, "pages of ada", got, []port.Page{tieA, tieB, late})
}
