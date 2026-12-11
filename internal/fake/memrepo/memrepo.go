// Package memrepo is an in-memory port.Repo for tests. Transactions run one
// at a time, each on a copy of the data that replaces it only on commit, so a
// transaction that fails or panics leaves no trace.
package memrepo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"sync/atomic"
	"time"

	"golang.org/x/sync/semaphore"

	"gosuda.org/dalbang/internal/port"
)

var errTxDone = errors.New("memrepo: transaction used after it ended")

// Repo keeps one in-memory copy of everything a port.Repo stores. Only the
// transaction or blob call holding turn reads or replaces data or blobs.
type Repo struct {
	turn  *semaphore.Weighted
	data  data
	blobs map[port.BlobRef]storedBlob
}

// storedBlob is a blob's bytes with the time they were last put.
type storedBlob struct {
	data []byte
	put  time.Time
}

var _ port.Repo = (*Repo)(nil)

// New returns an empty Repo.
func New() *Repo {
	return &Repo{turn: semaphore.NewWeighted(1), data: data{
		accounts:  map[port.AccountID]storedAccount{},
		emails:    map[string]port.AccountID{},
		sessions:  map[port.SessionID]port.SessionRecord{},
		access:    map[port.TokenHash]port.SessionID{},
		refresh:   map[port.TokenHash]port.SessionID{},
		invites:   map[port.InviteID]port.InviteRecord{},
		codes:     map[port.TokenHash]port.InviteID{},
		computers: map[port.AccountID]port.ComputerRecord{},
		eventIDs:  map[port.EventID]bool{},
		bots:      map[port.BotID]port.Bot{},
		tasks:     map[port.TaskID]port.TaskRecord{},
		messages:  map[port.BotID][]storedMessage{},
		held:      map[port.BotID][][]byte{},
		calls:     map[callKey]storedCall{},
		approvals: map[port.ApprovalID]port.ApprovalRecord{},
		images:    map[imageKey]time.Time{},
		holds:     map[holdKey]bool{},
		rules:     map[port.RuleID]port.RuleRecord{},
		vaultKeys: map[port.AccountID]port.AccountKeyRecord{},
		vault:     map[port.VaultItemID]port.VaultRecord{},
		retired:   map[port.AccountID][]port.Sealed{},
		forms:     map[port.SecureFormID]port.SecureFormRecord{},
		memory:    map[port.MemoryEntryID]port.MemoryEntry{},
		routines:  map[port.RoutineID]port.Routine{},
		runs:      map[port.RoutineRunID]storedRun{},
		skills:    map[port.SkillID]port.Skill{},
		mcp:       map[port.MCPServerID]port.MCPServerRecord{},
		signIns:   map[port.TokenHash]port.MCPSignIn{},
		landings:  map[port.MCPServerID]port.MCPLanding{},
		pages:     map[port.PageID]port.Page{},
		channels:  map[port.ChannelID]port.ChannelRecord{},
		inbox:     map[port.ChannelMessageID]port.ChannelMessage{},
		xSignIns:  map[port.TokenHash]port.XSignIn{},
		xLandings: map[port.AccountID]port.XLanding{},
		teams:     map[port.TeamID]port.Team{},
		members:   map[port.AccountID]port.Membership{},
		providers: map[port.TeamID]port.SSOProvider{},
		idents:    map[identityKey]port.SSOIdentity{},
		flows:     map[port.TokenHash]port.SSOFlow{},
		grants:    map[port.TokenHash]port.SSOGrant{},
		appCodes:  map[port.TokenHash]port.AppCodeRecord{},
		mailLinks: map[port.TokenHash]port.EmailConfirmationRecord{},
		pushSubs:  map[port.PushSubscriptionID]port.PushSubscription{},
		attention: map[port.AttentionID]port.Attention{},
	}, blobs: map[port.BlobRef]storedBlob{}}
}

// Tx runs fn on a copy of the data and keeps the copy only when fn returns
// nil. Holding turn for the whole of fn makes every transaction
// serializable. A Tx whose ctx ends while it waits for turn fails with
// ErrUnavailable, as dal does while its connection is in use.
func (r *Repo) Tx(ctx context.Context, fn func(context.Context, port.RepoTx) error) error {
	if err := r.turn.Acquire(ctx, 1); err != nil {
		return fmt.Errorf("memrepo: wait for the running transaction: %w: %w", port.ErrUnavailable, context.Cause(ctx))
	}
	defer r.turn.Release(1)

	t := &tx{data: r.data.clone()}
	defer t.done.Store(true)

	if err := fn(ctx, t); err != nil {
		return err
	}

	r.data = t.data

	return nil
}

// Ready returns nil: memory is always reachable and has nothing to migrate.
func (*Repo) Ready(context.Context) error { return nil }

type storedAccount struct {
	account port.Account
	hash    port.PasswordHash
}

type data struct {
	setupToken   port.TokenHash
	setupIssued  bool
	setupClaimed bool
	accounts     map[port.AccountID]storedAccount
	emails       map[string]port.AccountID
	sessions     map[port.SessionID]port.SessionRecord
	access       map[port.TokenHash]port.SessionID
	refresh      map[port.TokenHash]port.SessionID
	invites      map[port.InviteID]port.InviteRecord
	codes        map[port.TokenHash]port.InviteID
	computers    map[port.AccountID]port.ComputerRecord
	// events holds the log in Seq order; retention may leave gaps in it,
	// so lastSeq, the highest Seq ever given, hands out the next.
	events   []port.Event
	lastSeq  int64
	eventIDs map[port.EventID]bool
	bots     map[port.BotID]port.Bot
	tasks    map[port.TaskID]port.TaskRecord
	// messages holds each bot's transcript as MarshalJSON stored it, so a
	// message is checked as dal checks it and no caller shares its parts.
	messages map[port.BotID][]storedMessage
	// held holds each bot's held messages as messages holds its transcript.
	held      map[port.BotID][][]byte
	calls     map[callKey]storedCall
	callsMade int
	approvals map[port.ApprovalID]port.ApprovalRecord
	usage     []usedTokens
	// images holds when each image was last kept.
	images map[imageKey]time.Time
	// holds holds each blob a task holds; the blob sweep drops the holds of
	// tasks that have ended.
	holds     map[holdKey]bool
	rules     map[port.RuleID]port.RuleRecord
	vaultKeys map[port.AccountID]port.AccountKeyRecord
	vault     map[port.VaultItemID]port.VaultRecord
	retired   map[port.AccountID][]port.Sealed
	forms     map[port.SecureFormID]port.SecureFormRecord
	memory    map[port.MemoryEntryID]port.MemoryEntry
	routines  map[port.RoutineID]port.Routine
	runs      map[port.RoutineRunID]storedRun
	skills    map[port.SkillID]port.Skill
	mcp       map[port.MCPServerID]port.MCPServerRecord
	signIns   map[port.TokenHash]port.MCPSignIn
	landings  map[port.MCPServerID]port.MCPLanding
	pages     map[port.PageID]port.Page
	channels  map[port.ChannelID]port.ChannelRecord
	// inbox holds every message channels received, taken up or waiting.
	inbox    map[port.ChannelMessageID]port.ChannelMessage
	xSignIns map[port.TokenHash]port.XSignIn
	// xLandings is keyed by account, which parks at most one.
	xLandings map[port.AccountID]port.XLanding
	// xSince is the X mentions cursor, empty before the first.
	xSince    string
	teams     map[port.TeamID]port.Team
	members   map[port.AccountID]port.Membership
	providers map[port.TeamID]port.SSOProvider
	idents    map[identityKey]port.SSOIdentity
	flows     map[port.TokenHash]port.SSOFlow
	grants    map[port.TokenHash]port.SSOGrant
	cursor    int64
	appCodes  map[port.TokenHash]port.AppCodeRecord
	// mailLinks holds the links that confirm an address, by token hash.
	mailLinks map[port.TokenHash]port.EmailConfirmationRecord
	pushKey   []byte
	pushSubs  map[port.PushSubscriptionID]port.PushSubscription
	attention map[port.AttentionID]port.Attention
}

// storedMessage is a transcript message as MarshalJSON stored it, with the
// time it was appended.
type storedMessage struct {
	encoded  []byte
	appended time.Time
}

// imageKey is one image an account keeps.
type imageKey struct {
	account port.AccountID
	ref     port.BlobRef
}

// clone copies every map and list. Stored event payloads, computer
// failures, messages, cards, decisions, vault records, closures, routines'
// triggers, runs' failures, skills' files, MCP servers' slices, X sign-ins' verifiers and teams' rules are never
// written to, so the copies share them; an append to a copied list goes through slices.Clip, so it never
// writes into an array the original shares.
func (d data) clone() data {
	d.accounts = maps.Clone(d.accounts)
	d.emails = maps.Clone(d.emails)
	d.sessions = maps.Clone(d.sessions)
	d.access = maps.Clone(d.access)
	d.refresh = maps.Clone(d.refresh)
	d.invites = maps.Clone(d.invites)
	d.codes = maps.Clone(d.codes)
	d.computers = maps.Clone(d.computers)
	d.events = slices.Clone(d.events)
	d.eventIDs = maps.Clone(d.eventIDs)
	d.bots = maps.Clone(d.bots)
	d.tasks = maps.Clone(d.tasks)
	d.messages = maps.Clone(d.messages)
	d.held = maps.Clone(d.held)
	d.calls = maps.Clone(d.calls)
	d.approvals = maps.Clone(d.approvals)
	d.usage = slices.Clip(d.usage)
	d.images = maps.Clone(d.images)
	d.holds = maps.Clone(d.holds)
	d.rules = maps.Clone(d.rules)
	d.vaultKeys = maps.Clone(d.vaultKeys)
	d.vault = maps.Clone(d.vault)
	d.retired = maps.Clone(d.retired)
	d.forms = maps.Clone(d.forms)
	d.memory = maps.Clone(d.memory)
	d.routines = maps.Clone(d.routines)
	d.runs = maps.Clone(d.runs)
	d.skills = maps.Clone(d.skills)
	d.mcp = maps.Clone(d.mcp)
	d.signIns = maps.Clone(d.signIns)
	d.landings = maps.Clone(d.landings)
	d.pages = maps.Clone(d.pages)
	d.channels = maps.Clone(d.channels)
	d.inbox = maps.Clone(d.inbox)
	d.xSignIns = maps.Clone(d.xSignIns)
	d.xLandings = maps.Clone(d.xLandings)
	d.teams = maps.Clone(d.teams)
	d.members = maps.Clone(d.members)
	d.providers = maps.Clone(d.providers)
	d.idents = maps.Clone(d.idents)
	d.flows = maps.Clone(d.flows)
	d.grants = maps.Clone(d.grants)
	d.appCodes = maps.Clone(d.appCodes)
	d.mailLinks = maps.Clone(d.mailLinks)
	d.pushSubs = maps.Clone(d.pushSubs)
	d.attention = maps.Clone(d.attention)

	return d
}

type tx struct {
	data data
	done atomic.Bool
}

var _ port.RepoTx = (*tx)(nil)

// live returns the transaction's data, or an error once Tx has returned.
func (t *tx) live() (*data, error) {
	if t.done.Load() {
		return nil, errTxDone
	}

	return &t.data, nil
}

func (t *tx) SetupToken(context.Context) (port.TokenHash, error) {
	d, err := t.live()

	switch {
	case err != nil:
		return port.TokenHash{}, err
	case d.setupClaimed:
		return port.TokenHash{}, port.ErrSetupClaimed
	case !d.setupIssued:
		return port.TokenHash{}, port.ErrNotFound
	default:
		return d.setupToken, nil
	}
}

func (t *tx) PutSetupToken(_ context.Context, h port.TokenHash) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case d.setupClaimed:
		return port.ErrSetupClaimed
	default:
		d.setupToken, d.setupIssued = h, true

		return nil
	}
}

func (t *tx) ClaimSetup(context.Context) error {
	d, err := t.live()

	switch {
	case err != nil:
		return err
	case d.setupClaimed:
		return port.ErrSetupClaimed
	default:
		d.setupToken, d.setupIssued, d.setupClaimed = port.TokenHash{}, false, true

		return nil
	}
}

func (t *tx) CreateAccount(_ context.Context, a port.Account, h port.PasswordHash) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	if h == "" {
		return errors.New("memrepo: an account needs a password hash")
	}

	email := asciiLower(a.Email)
	if _, taken := d.accounts[a.ID]; taken {
		return port.ErrConflict
	}

	if _, taken := d.emails[email]; taken {
		return port.ErrConflict
	}

	d.accounts[a.ID] = storedAccount{account: a, hash: h}
	d.emails[email] = a.ID

	return nil
}

func (t *tx) Account(_ context.Context, id port.AccountID) (port.Account, error) {
	d, err := t.live()
	if err != nil {
		return port.Account{}, err
	}

	stored, ok := d.accounts[id]
	if !ok {
		return port.Account{}, port.ErrNotFound
	}

	return stored.account, nil
}

func (t *tx) AccountByEmail(_ context.Context, email string) (port.Account, port.PasswordHash, error) {
	d, err := t.live()
	if err != nil {
		return port.Account{}, "", err
	}

	id, ok := d.emails[asciiLower(email)]
	if !ok {
		return port.Account{}, "", port.ErrNotFound
	}

	stored := d.accounts[id]

	return stored.account, stored.hash, nil
}

func (t *tx) CreateSession(_ context.Context, s port.SessionRecord) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	_, idTaken := d.sessions[s.ID]
	_, accessTaken := d.access[s.Current.AccessHash]
	_, refreshTaken := d.refresh[s.Current.RefreshHash]

	if idTaken || accessTaken || refreshTaken {
		return port.ErrConflict
	}

	if _, stored := d.accounts[s.AccountID]; !stored {
		return fmt.Errorf("memrepo: session %s names account %s, which is not stored", s.ID, s.AccountID)
	}

	d.sessions[s.ID] = s
	d.access[s.Current.AccessHash] = s.ID
	d.refresh[s.Current.RefreshHash] = s.ID

	return nil
}

func (t *tx) SessionByAccess(_ context.Context, h port.TokenHash) (port.SessionRecord, error) {
	return t.sessionBy(func(d *data) (port.SessionID, bool) {
		id, ok := d.access[h]

		return id, ok
	})
}

func (t *tx) Session(_ context.Context, id port.SessionID) (port.SessionRecord, error) {
	return t.sessionBy(func(d *data) (port.SessionID, bool) {
		_, ok := d.sessions[id]

		return id, ok
	})
}

func (t *tx) SessionByRefresh(_ context.Context, h port.TokenHash) (port.SessionRecord, error) {
	return t.sessionBy(func(d *data) (port.SessionID, bool) {
		id, ok := d.refresh[h]

		return id, ok
	})
}

func (t *tx) sessionBy(index func(*data) (port.SessionID, bool)) (port.SessionRecord, error) {
	d, err := t.live()
	if err != nil {
		return port.SessionRecord{}, err
	}

	id, ok := index(d)
	if !ok {
		return port.SessionRecord{}, port.ErrNotFound
	}

	return d.sessions[id], nil
}

// RotateSession forgets the replaced access hash and keeps the replaced
// refresh hash, which is how SessionByRefresh catches a reuse.
func (t *tx) RotateSession(_ context.Context, id port.SessionID, next port.SessionHashes) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	s, ok := d.sessions[id]
	if !ok {
		return port.ErrNotFound
	}

	_, accessTaken := d.access[next.AccessHash]
	_, refreshTaken := d.refresh[next.RefreshHash]

	if accessTaken || refreshTaken {
		return port.ErrConflict
	}

	delete(d.access, s.Current.AccessHash)
	s.Current = next
	d.sessions[id] = s
	d.access[next.AccessHash] = id
	d.refresh[next.RefreshHash] = id

	return nil
}

func (t *tx) RevokeSession(_ context.Context, id port.SessionID) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	s, ok := d.sessions[id]

	switch {
	case !ok:
		return port.ErrNotFound
	case s.Revoked:
		return port.ErrConflict
	default:
		s.Revoked = true
		d.sessions[id] = s

		return nil
	}
}

func (t *tx) CreateInvite(_ context.Context, inv port.InviteRecord) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	_, idTaken := d.invites[inv.ID]
	_, codeTaken := d.codes[inv.CodeHash]

	if idTaken || codeTaken {
		return port.ErrConflict
	}

	if _, stored := d.accounts[inv.CreatedBy]; !stored {
		return fmt.Errorf("memrepo: invite %s names account %s, which is not stored", inv.ID, inv.CreatedBy)
	}

	if err := d.checkPlacement(inv); err != nil {
		return err
	}

	d.invites[inv.ID] = inv
	d.codes[inv.CodeHash] = inv.ID

	return nil
}

func (t *tx) InviteByCode(_ context.Context, h port.TokenHash) (port.InviteRecord, error) {
	d, err := t.live()
	if err != nil {
		return port.InviteRecord{}, err
	}

	id, ok := d.codes[h]
	if !ok {
		return port.InviteRecord{}, port.ErrNotFound
	}

	return d.invites[id], nil
}

func (t *tx) AcceptInvite(_ context.Context, id port.InviteID) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	inv, ok := d.invites[id]

	switch {
	case !ok:
		return port.ErrNotFound
	case inv.Accepted:
		return port.ErrConflict
	default:
		inv.Accepted = true
		d.invites[id] = inv

		return nil
	}
}

func (t *tx) Computer(_ context.Context, owner port.AccountID) (port.ComputerRecord, error) {
	d, err := t.live()
	if err != nil {
		return port.ComputerRecord{}, err
	}

	rec, ok := d.computers[owner]
	if !ok {
		return port.ComputerRecord{}, port.ErrNotFound
	}

	return ownFailure(rec), nil
}

func (t *tx) PutComputer(_ context.Context, rec port.ComputerRecord) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	if _, stored := d.accounts[rec.Owner]; !stored {
		return fmt.Errorf("memrepo: computer names account %s, which is not stored", rec.Owner)
	}

	d.computers[rec.Owner] = ownFailure(rec)

	return nil
}

func (t *tx) Computers(context.Context) ([]port.ComputerRecord, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	records := make([]port.ComputerRecord, 0, len(d.computers))
	for _, owner := range slices.Sorted(maps.Keys(d.computers)) {
		records = append(records, ownFailure(d.computers[owner]))
	}

	return records, nil
}

// ownFailure gives rec a failure, held sites and held tabs of its own, so a
// caller that changes the failure, the sites or the tabs it put or got
// changes nothing stored.
func ownFailure(rec port.ComputerRecord) port.ComputerRecord {
	if rec.Status.Failure != nil {
		f := *rec.Status.Failure
		rec.Status.Failure = &f
	}

	rec.HeldSites = slices.Clone(rec.HeldSites)
	rec.HeldTabs = slices.Clone(rec.HeldTabs)

	return rec
}

// AppendEvents checks every event before it appends any, so a failed call
// appends nothing. It checks each event's payload before its ID, the order
// in which SQLite's constraints fire in dal. It keeps its own copy of each
// payload.
func (t *tx) AppendEvents(_ context.Context, events ...port.Event) error {
	d, err := t.live()
	if err != nil {
		return err
	}

	batch := make(map[port.EventID]bool, len(events))
	for _, e := range events {
		if !json.Valid(e.Payload) {
			return fmt.Errorf("memrepo: payload of event %s is not JSON", e.ID)
		}

		if d.eventIDs[e.ID] || batch[e.ID] {
			return port.ErrConflict
		}

		batch[e.ID] = true
	}

	for _, e := range events {
		d.lastSeq++
		e.Seq = d.lastSeq
		e.Payload = bytes.Clone(e.Payload)
		d.events = append(d.events, e)
		d.eventIDs[e.ID] = true
	}

	return nil
}

func (t *tx) Events(_ context.Context, after int64, limit int) ([]port.Event, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	later := d.eventsAfter(after)
	page := later[:min(max(limit, 0), len(later))]

	out := make([]port.Event, len(page))
	for i, e := range page {
		e.Payload = bytes.Clone(e.Payload)
		out[i] = e
	}

	return out, nil
}

func (t *tx) StreamEvents(_ context.Context, stream string, after int64, limit int) ([]port.Event, error) {
	d, err := t.live()
	if err != nil {
		return nil, err
	}

	var out []port.Event

	for _, e := range d.eventsAfter(after) {
		if len(out) >= limit {
			break
		}

		if e.Stream == stream {
			e.Payload = bytes.Clone(e.Payload)
			out = append(out, e)
		}
	}

	return out, nil
}

// eventsAfter returns the events whose Seq is greater than after, which
// the log's Seq order lets a binary search find.
func (d *data) eventsAfter(after int64) []port.Event {
	return d.events[sort.Search(len(d.events), func(i int) bool { return d.events[i].Seq > after }):]
}

// asciiLower folds ASCII letters only, the way the port matches emails.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}

	return string(b)
}
