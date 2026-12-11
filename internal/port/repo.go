package port

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"time"
)

// TokenHash is the SHA-256 digest of a raw token: a setup token, an access
// or refresh token, or an invite code. Each of those carries at least 128
// random bits, so an unsalted fast hash resists guessing and keeps lookups
// indexable.
type TokenHash [sha256.Size]byte

// PasswordHash is a password as internal/app encodes it (argon2id). Storage
// keeps it as given and never interprets it.
type PasswordHash string

// SessionHashes are the hashes and expiries of a session's current tokens.
type SessionHashes struct {
	AccessHash       TokenHash
	AccessExpiresAt  time.Time
	RefreshHash      TokenHash
	RefreshExpiresAt time.Time
}

// SessionRecord is a session as storage keeps it: one family of rotating
// tokens, known by the hashes of its current ones.
type SessionRecord struct {
	ID        SessionID
	AccountID AccountID
	Current   SessionHashes
	Revoked   bool
}

// InviteRecord is an invite as storage keeps it, with the hash of its code
// in place of the code.
type InviteRecord struct {
	ID        InviteID
	CodeHash  TokenHash
	Email     string
	Role      Role
	ExpiresAt time.Time
	CreatedBy AccountID
	Accepted  bool
	// Team is the team the invite places its holder into with TeamRole,
	// and empty for an invite onto the server alone. An invite into a team
	// makes an instance member, never an admin, and never a team owner;
	// storage refuses any other with a storage failure, and refuses a team
	// that is not stored.
	Team     TeamID
	TeamRole TeamRole
}

// ComputerRecord is an account's computer as storage keeps it: its status
// and the checkpoint its next wake restores from, empty when there is none.
type ComputerRecord struct {
	Owner      AccountID
	Status     ComputerStatus
	Checkpoint CheckpointRef
	// HeldTabs are the tabs of the checkpoint's browser that a fill wrote a
	// value too short to mask into, or whose submit may have shown it in, so
	// the computer it restores holds them back as the saved one did. The
	// browser is restored as a process, so its tabs keep their IDs.
	HeldTabs []TabID
	// HeldSites are the sites a filled value too short to mask went to, once
	// for each such fill, where the checkpoint cannot name the tabs that hold
	// it: one saved before HeldTabs, or while a fill's tabs went unlisted. They
	// name no tab, so a checkpoint with HeldSites and no HeldTabs holds every
	// tab of the computer it restores.
	HeldSites []string
}

// Repo is the persistence port, implemented by internal/dal. Raw tokens and
// passwords never cross it; only their hashes do.
type Repo interface {
	BlobStore

	// SweepBlobs deletes, in one step, every blob put before before that no
	// stored record names: no transcript or held message, at any depth of
	// its parts, no bot's avatar, no skill's file and no kept image; and that
	// no task that has not ended holds (BlobHoldStore). It forgets the
	// holds of tasks that have ended, and returns how many blobs it deleted.
	// It works outside transactions, as the BlobStore does, and fails with
	// ErrUnavailable as Tx does.
	SweepBlobs(ctx context.Context, before time.Time) (int, error)

	// Tx runs fn exactly once, in one transaction with serializable
	// isolation: concurrent transactions end as if they had run one at a
	// time. The one-time setup claim and refresh-token reuse detection rely
	// on that, since two transactions must never both consume one token.
	//
	// Tx commits when fn returns nil and rolls back when fn returns an error
	// or panics; the panic goes on after the rollback. A use case that must
	// keep a write and still fail, such as the revocation on refresh-token
	// reuse, returns nil from fn and fails after Tx. tx is dead once fn
	// returns, and fn must not call Tx. Tx returns fn's error unchanged; when
	// storage cannot begin the transaction because it is unreachable, busy or
	// not migrated yet, or ctx ends while Tx waits for another transaction,
	// the error wraps ErrUnavailable.
	Tx(ctx context.Context, fn func(ctx context.Context, tx RepoTx) error) error

	// Ready returns nil when storage is reachable and migrated to exactly
	// the steps this binary knows, none missing and none unknown, and an
	// error wrapping ErrUnavailable otherwise.
	Ready(ctx context.Context) error
}

// RepoTx is the operations of one transaction. A lookup or an update of a
// missing key fails with ErrNotFound and a create whose key is taken with
// ErrConflict; any other error is a storage failure. A method that fails with
// ErrNotFound, ErrConflict or ErrSetupClaimed changes nothing, and fn may go
// on. After any other failure fn must return an error, since storage may have
// ended the transaction with it.
type RepoTx interface {
	SetupStore
	AccountStore
	SessionStore
	SessionLookup
	InviteStore
	ComputerStore
	EventLog
	BotStore
	TaskStore
	TranscriptStore
	ToolCallStore
	ApprovalStore
	UsageStore
	ImageStore
	BlobHoldStore
	RuleStore
	VaultKeyStore
	VaultStore
	RetiredVaultStore
	SecureFormStore
	MemoryStore
	MemoryDecisionStore
	RoutineStore
	TriggerStore
	RoutineRunStore
	SkillStore
	MCPServerStore
	MCPSignInStore
	PageStore
	ChannelStore
	ChannelWatchStore
	ChannelMessageStore
	XLinkStore
	XMentionStore
	TeamStore
	MemberStore
	SharingStore
	SSOProviderStore
	SSOIdentityStore
	SSOFlowStore
	RetentionStore
	ExportCursorStore
	AppCodeStore
	EmailConfirmationStore
	PushStore
	AttentionStore
	EscalationStore
}

// SetupStore keeps the setup token hash until the instance is claimed.
type SetupStore interface {
	// SetupToken returns the hash of the current setup token. It fails with
	// ErrNotFound before the first PutSetupToken and with ErrSetupClaimed
	// after ClaimSetup.
	SetupToken(ctx context.Context) (TokenHash, error)

	// PutSetupToken makes h the only setup token hash, replacing any earlier
	// one. It fails with ErrSetupClaimed after ClaimSetup.
	PutSetupToken(ctx context.Context, h TokenHash) error

	// ClaimSetup marks the instance claimed for good and forgets the setup
	// token hash. It fails with ErrSetupClaimed when it ran before.
	ClaimSetup(ctx context.Context) error
}

// AccountStore keeps accounts with their password hashes. An account is
// never stored without one.
type AccountStore interface {
	// CreateAccount stores a with its password hash. It fails with
	// ErrConflict when the ID is taken or the email matches a stored one,
	// ignoring ASCII letter case.
	CreateAccount(ctx context.Context, a Account, h PasswordHash) error

	Account(ctx context.Context, id AccountID) (Account, error)

	// AccountByEmail returns the account whose email matches, ignoring ASCII
	// letter case, with its password hash.
	AccountByEmail(ctx context.Context, email string) (Account, PasswordHash, error)

	// ChangeAccountEmail replaces the email of the account id and clears
	// Account.EmailConfirmed. It fails with ErrNotFound for an unknown id,
	// and with ErrConflict when another account has the email, ignoring
	// ASCII letter case: the account's own email in another letter case is
	// no other account's.
	ChangeAccountEmail(ctx context.Context, id AccountID, email string) error

	// ConfirmAccountEmail sets Account.EmailConfirmed of the account id. It
	// fails with ErrNotFound for an unknown id.
	ConfirmAccountEmail(ctx context.Context, id AccountID) error
}

// SessionStore keeps sessions, which SessionLookup finds. Each session
// names a stored account, and CreateSession refuses a session for a
// missing one with a storage failure.
type SessionStore interface {
	// CreateSession stores s. It fails with ErrConflict when the ID or a
	// token hash is taken, whether or not the account is stored. A refresh
	// hash stays taken for as long as SessionByRefresh finds it, rotated away
	// or not, so one refresh token never names two sessions.
	CreateSession(ctx context.Context, s SessionRecord) error

	// RotateSession replaces the current hashes and expiries of session id
	// with next. The refresh hash it replaces stays findable through
	// SessionByRefresh as long as the session is stored, so a later reuse is
	// caught. It fails with ErrConflict when a hash in next is taken, as
	// CreateSession counts it, the session's own current hashes included.
	RotateSession(ctx context.Context, id SessionID, next SessionHashes) error

	// RevokeSession marks session id revoked; it stays findable. It fails
	// with ErrConflict when the session was revoked before, so one session
	// gets one revocation.
	RevokeSession(ctx context.Context, id SessionID) error
}

// SessionLookup finds stored sessions, revoked or not: by the hashes of
// their tokens, and by ID.
type SessionLookup interface {
	// SessionByAccess returns the session whose current access hash is h,
	// revoked or not.
	SessionByAccess(ctx context.Context, h TokenHash) (SessionRecord, error)

	// SessionByRefresh returns the session whose refresh hash is h now or was
	// h before a rotation, revoked or not. A result whose
	// Current.RefreshHash differs from h means h was rotated away: a reuse.
	SessionByRefresh(ctx context.Context, h TokenHash) (SessionRecord, error)

	// Session returns session id, revoked or not, so the push rung can skip
	// the subscriptions of a session that ended.
	Session(ctx context.Context, id SessionID) (SessionRecord, error)
}

// InviteStore keeps invites, found by the hashes of their codes. Each invite
// names the stored account that created it, and CreateInvite refuses an
// invite from a missing one with a storage failure.
type InviteStore interface {
	// CreateInvite stores inv. It fails with ErrConflict when the ID or the
	// code hash is taken, whether or not the account is stored.
	CreateInvite(ctx context.Context, inv InviteRecord) error

	// InviteByCode returns the invite whose code hash is h, accepted or not.
	InviteByCode(ctx context.Context, h TokenHash) (InviteRecord, error)

	// AcceptInvite marks invite id accepted. It fails with ErrConflict when
	// the invite was accepted before.
	AcceptInvite(ctx context.Context, id InviteID) error
}

// ComputerStore keeps each account's computer, so its lifecycle survives a
// restart. Each record names a stored account, and PutComputer refuses one
// for a missing account with a storage failure. Storage keeps a status as
// given: CheckTransition is the app's to apply.
type ComputerStore interface {
	// Computer returns owner's record. It fails with ErrNotFound when owner
	// has none, as before the computer's first wake.
	Computer(ctx context.Context, owner AccountID) (ComputerRecord, error)

	// PutComputer makes rec the record of rec.Owner, replacing any earlier
	// one.
	PutComputer(ctx context.Context, rec ComputerRecord) error

	// Computers returns every record in the byte order of Owner, so a
	// starting server can settle the computers that ran when it stopped.
	Computers(ctx context.Context) ([]ComputerRecord, error)
}

// EventLog only grows at its end: no operation changes an entry, and only
// RetentionStore.DropStreamEvents removes old ones.
type EventLog interface {
	// AppendEvents appends events in order and gives each the next Seq,
	// ignoring any Seq they carry. It fails with ErrConflict when an ID is
	// taken. Every payload must be valid JSON: a call holding one that is
	// not, nil included, fails with a storage failure. When one call breaks
	// both rules, the first offending event in order decides the error; an
	// event whose payload is not JSON and whose ID is taken fails with a
	// storage failure.
	AppendEvents(ctx context.Context, events ...Event) error

	// Events returns up to limit events whose Seq is greater than after, in
	// Seq order, and none when limit is not positive.
	Events(ctx context.Context, after int64, limit int) ([]Event, error)

	// StreamEvents returns what Events does, but of stream's events only,
	// without reading the others.
	StreamEvents(ctx context.Context, stream string, after int64, limit int) ([]Event, error)
}

// BlobStore keeps bytes by their content: screenshots, avatars and
// generated media. It works outside transactions, so an adapter reads and
// writes blobs without holding one. A use case puts a blob before the Tx
// that stores its ref, and never calls the BlobStore from inside fn, as fn
// never calls Tx: storage may need for the blob the one connection the
// transaction holds, so the call would wait until ctx ends. A blob whose
// ref no stored record names stays until Repo.SweepBlobs deletes it. Blob bytes
// belong to the store: neither a put's argument nor a read's result is
// shared with it.
type BlobStore interface {
	// PutBlob stores data and returns BlobRefOf(data), and makes now the
	// blob's put time. Putting bytes that are stored already only moves
	// their put time, so a sweep cannot take bytes a use case has just put
	// and is about to name. It fails with ErrUnavailable as Tx does.
	PutBlob(ctx context.Context, data []byte) (BlobRef, error)

	// Blob returns the bytes ref names, and fails with ErrNotFound when the
	// store lacks them.
	Blob(ctx context.Context, ref BlobRef) ([]byte, error)

	// BlobSize returns how many bytes ref names without reading them, and
	// fails with ErrNotFound when the store lacks them.
	BlobSize(ctx context.Context, ref BlobRef) (int64, error)
}

// BlobRefOf returns the ref of data: its SHA-256, so equal bytes share one
// ref and a ref never names other bytes.
func BlobRefOf(data []byte) BlobRef {
	sum := sha256.Sum256(data)

	return BlobRef("sha256-" + hex.EncodeToString(sum[:]))
}

// ImageStore keeps which images each account's tasks showed their model:
// the screenshots and generated PNGs of tool results. A blob has no owner of
// its own, since equal bytes share one ref, so this is what ties an image to
// the accounts that may use it, as a bot's avatar. Each record names a stored
// account, and KeepImage refuses a missing one with a storage failure.
type ImageStore interface {
	// KeepImage records ref as an image of account, kept now. Keeping it
	// again only moves its kept time to now.
	KeepImage(ctx context.Context, account AccountID, ref BlobRef) error

	// HasImage reports whether account keeps ref.
	HasImage(ctx context.Context, account AccountID, ref BlobRef) (bool, error)

	// DropOldImages forgets account's images kept before before that
	// nothing of account's still names: no transcript or held message of
	// any of its bots, and no avatar of one. It returns how many it forgot.
	DropOldImages(ctx context.Context, account AccountID, before time.Time) (int, error)
}

// BotStore keeps bots. Each names a stored account as its owner, and
// CreateBot refuses a bot of a missing one with a storage failure. A bot
// created with Team set needs an owner in that team, and one created with
// TeamBot set needs a stored, shared Team Bot whose team holds its owner,
// and is the owner's only chat with it: CreateBot refuses a second chat
// with ErrConflict and every other breach with a storage failure. A bot
// never sets both. Whether
// the deployment offers the model and the blob store holds the avatar are
// the app's to check.
type BotStore interface {
	// CreateBot stores b. It fails with ErrConflict when b.ID is taken.
	CreateBot(ctx context.Context, b Bot) error

	Bot(ctx context.Context, id BotID) (Bot, error)

	// Bots returns owner's bots, archived ones too, oldest first: by
	// CreatedAt, then by ID's byte order. An owner with none, stored or not,
	// has an empty list.
	Bots(ctx context.Context, owner AccountID) ([]Bot, error)

	// UpdateBot replaces the settings and the status of the stored bot b.ID
	// with b's. Owner, CreatedAt, Team and TeamBot stay as stored, whatever
	// b holds, since a bot never changes hands and SharingStore.SetBotTeam
	// alone shares it.
	UpdateBot(ctx context.Context, b Bot) error
}

// TaskRecord is a task as storage keeps it.
type TaskRecord struct {
	ID     TaskID
	Bot    BotID
	Status TaskStatus
	// Origin is what started the task; it never changes.
	Origin    TaskOrigin
	CreatedAt time.Time
}

// TaskStore keeps tasks. Each names a stored bot and a valid origin, and
// CreateTask refuses a task of a missing bot or an unknown origin with a
// storage failure. A bot has at most one task
// that has not ended (TaskState.Ended), which storage enforces, so two
// messages posted at once cannot start two tasks. Storage keeps a status as
// given: CheckTaskTransition is the app's to apply.
type TaskStore interface {
	// CreateTask stores rec. It fails with ErrConflict when rec.ID is taken,
	// or when rec has not ended and its bot has a task that has not ended.
	CreateTask(ctx context.Context, rec TaskRecord) error

	Task(ctx context.Context, id TaskID) (TaskRecord, error)

	// OpenTask returns bot's task that has not ended, and fails with
	// ErrNotFound when it has none.
	OpenTask(ctx context.Context, bot BotID) (TaskRecord, error)

	// SetTaskStatus makes s the status of task id. It fails with ErrConflict
	// when s has not ended and the task's bot has another task that has not
	// ended.
	SetTaskStatus(ctx context.Context, id TaskID, s TaskStatus) error

	// OpenTasks returns every task that has not ended, in the byte order of
	// ID, so a starting server can settle the tasks that ran when it stopped.
	OpenTasks(ctx context.Context) ([]TaskRecord, error)
}

// BlobHoldStore keeps which blobs the tasks hold: those their calls made,
// which no stored record names until the task appends the results.
type BlobHoldStore interface {
	// HoldBlobs records that task holds refs. Repo.SweepBlobs keeps a held
	// blob however old its put, until the task has ended, so a task that
	// waits for a person holds back its own blobs and no one else's. Holding
	// a ref again changes nothing, and the blobs need not be stored. A task
	// that is not stored fails with a storage failure; with no refs HoldBlobs
	// does nothing.
	HoldBlobs(ctx context.Context, task TaskID, refs ...BlobRef) error
}

// TranscriptStore keeps each bot's transcript, the one conversation its
// model requests carry across all its tasks. It only grows at its end, as
// Message requires: no operation changes or reorders a message, and only
// RetentionStore.DropTranscriptPrefix removes old ones.
type TranscriptStore interface {
	// AppendMessages appends msgs to the end of bot's transcript, in order.
	// A message MarshalJSON refuses, or a missing bot, fails with a storage
	// failure and appends none of msgs.
	AppendMessages(ctx context.Context, bot BotID, msgs ...Message) error

	// Transcript returns bot's messages in the order they were appended, the
	// bytes of continuations and tool arguments unchanged. A bot with none
	// has an empty transcript; a missing bot fails with ErrNotFound.
	Transcript(ctx context.Context, bot BotID) ([]Message, error)

	// HoldMessage keeps msg for bot outside its transcript until AppendHeld,
	// so a message posted while the transcript cannot take it, between a
	// call and its result, outlives the process that took it. A message
	// MarshalJSON refuses, or a missing bot, fails with a storage failure.
	HoldMessage(ctx context.Context, bot BotID, msg Message) error

	// AppendHeld appends bot's held messages to the end of its transcript, in
	// the order they were held, holds none after, and returns how many it
	// appended. A missing bot fails with a storage failure.
	AppendHeld(ctx context.Context, bot BotID) (int, error)
}

// ToolCallStore keeps the tool calls of tasks, known by their task and ID.
// Each names a stored task, and CreateToolCall refuses a call of a missing
// one with a storage failure. What identifies the frozen call, its tool,
// effect, digest and card, is set once at creation; only its status and
// result size change after.
type ToolCallStore interface {
	// CreateToolCall stores rec. It fails with ErrConflict when rec.Task
	// holds a call with rec.ID.
	CreateToolCall(ctx context.Context, rec ToolCallRecord) error

	ToolCall(ctx context.Context, task TaskID, id ToolCallID) (ToolCallRecord, error)

	// UpdateToolCall sets the status and result size of the stored call
	// rec.Task and rec.ID name to rec's; its other fields stay as created,
	// whatever rec holds.
	UpdateToolCall(ctx context.Context, rec ToolCallRecord) error

	// ToolCalls returns the calls of task in the order they were created. A
	// task with none has an empty list; a missing task fails with
	// ErrNotFound.
	ToolCalls(ctx context.Context, task TaskID) ([]ToolCallRecord, error)
}

// CardDecision is the decision that settled an approval card.
type CardDecision struct {
	Verdict Verdict
	Source  DecisionSource
	At      time.Time
	// Rule is the Allow rule an always_allow saved, and empty for every
	// other verdict. The rule may be deleted later; the decision keeps its
	// ID.
	Rule RuleID
}

// Validate refuses an unknown verdict or source, an allow by anything but
// a person, since a lapse, a stop and an abandoned call deny (Invariant 3),
// and a rule on any verdict but always_allow or none on one.
func (d CardDecision) Validate() error {
	switch {
	case d.Verdict != VerdictAllowOnce && d.Verdict != VerdictAlwaysAllow && d.Verdict != VerdictDeny:
		return &InvalidError{Field: "verdict", Reason: "must be allow_once, always_allow or deny"}
	case !slices.Contains([]DecisionSource{DecidedByPerson, DecidedOnExpiry, DecidedByStop, DecidedOnAbandon}, d.Source):
		return &InvalidError{Field: "source", Reason: "must be person, expiry, stop or abandoned"}
	case d.Verdict.Allows() && d.Source != DecidedByPerson:
		return &InvalidError{Field: "verdict", Reason: "only a person allows; a lapse, a stop or an abandoned call denies"}
	case (d.Verdict == VerdictAlwaysAllow) != (d.Rule != ""):
		return &InvalidError{Field: "rule", Reason: "an always_allow names the rule it saved, and nothing else does"}
	default:
		return nil
	}
}

// ApprovalRecord is an approval card as storage keeps it, with the decision
// that settled it, nil while it waits.
type ApprovalRecord struct {
	Card     ApprovalCard
	Decision *CardDecision
}

// ApprovalStore keeps approval cards and the first decision on each. Each
// card names a stored tool call by Task and Call, and CreateApproval refuses
// a card of a missing one with a storage failure. Whether a card has lapsed
// is the app's to judge; storage only keeps the first decision, so two
// devices deciding at once cannot both win.
type ApprovalStore interface {
	// CreateApproval stores card, undecided. It fails with ErrConflict when
	// card.ID is taken.
	CreateApproval(ctx context.Context, card ApprovalCard) error

	Approval(ctx context.Context, id ApprovalID) (ApprovalRecord, error)

	// DecideApproval records d as the decision on card id. It fails with
	// ErrConflict when the card was decided before, keeping that decision,
	// and with a storage failure when d fails its Validate.
	DecideApproval(ctx context.Context, id ApprovalID, d CardDecision) error
}

// UsageStore keeps the tokens each model call used, for budgets. Each record
// names a stored account and bot, and exactly one of a stored task and a
// voice session, which storage does not keep otherwise; RecordUsage refuses
// any other record with a storage failure.
type UsageStore interface {
	// RecordUsage stores rec as used at at.
	RecordUsage(ctx context.Context, at time.Time, rec UsageRecord) error

	// AccountTokens returns the sum of the tokens of account's records used
	// at or after from and before to, so ranges such as those of UsageMonth
	// that meet count each record once. An account with none, stored or
	// not, used zero.
	AccountTokens(ctx context.Context, account AccountID, from, to time.Time) (TokenUsage, error)

	// TaskModelCalls returns how many records name task: the model calls of
	// the task that answered. A task with none, stored or not, made zero.
	TaskModelCalls(ctx context.Context, task TaskID) (int, error)
}

// RuleRecord is a rule of an account as storage keeps it. Built-in rules
// are internal/app's data and never stored.
type RuleRecord struct {
	ID        RuleID
	Owner     AccountID
	Kind      RuleKind
	Scope     RuleScope
	CreatedAt time.Time
}

// RuleStore keeps the accounts' own rules. Each names a stored account, and
// CreateRule refuses a rule of a missing one with a storage failure; a
// rule whose kind or scope fails RuleInput.Validate is refused the same way
// on create and update. The cap of MaxRulesPerKind is the app's to apply.
type RuleStore interface {
	// CreateRule stores rec. It fails with ErrConflict when rec.ID is taken.
	CreateRule(ctx context.Context, rec RuleRecord) error

	Rule(ctx context.Context, id RuleID) (RuleRecord, error)

	// Rules returns owner's rules, oldest first: by CreatedAt, then by ID's
	// byte order. An owner with none, stored or not, has an empty list.
	Rules(ctx context.Context, owner AccountID) ([]RuleRecord, error)

	// UpdateRule replaces the kind and scope of the stored rule rec.ID with
	// rec's. Owner and CreatedAt stay as created, whatever rec holds.
	UpdateRule(ctx context.Context, rec RuleRecord) error

	// DeleteRule deletes rule id.
	DeleteRule(ctx context.Context, id RuleID) error
}

// VaultKeyStore keeps each account's wrapped vault key. Each names a stored
// account, and CreateAccountKey refuses a key of a missing one, or one whose
// bytes fail Sealed.Validate, with a storage failure.
type VaultKeyStore interface {
	// CreateAccountKey stores rec. An account gets one key for good: a
	// second fails with ErrConflict.
	CreateAccountKey(ctx context.Context, rec AccountKeyRecord) error

	// AccountKey returns account's key, and fails with ErrNotFound before
	// its first CreateAccountKey.
	AccountKey(ctx context.Context, account AccountID) (AccountKeyRecord, error)
}

// VaultStore keeps the vault's items, whose values only ever arrive sealed.
// Every item names a stored account, and a create of one for a missing
// account fails with a storage failure, as does an item whose sealed values
// fail Sealed.Validate. Item names are unique per owner.
type VaultStore interface {
	// CreateVaultItem stores rec. It fails with ErrConflict when the ID is
	// taken or the owner has an item of that name.
	CreateVaultItem(ctx context.Context, rec VaultRecord) error

	VaultItem(ctx context.Context, id VaultItemID) (VaultRecord, error)

	// VaultItems returns every item of owner's, those that serve one task
	// too, by name in byte order. An owner with none, stored or not, has an
	// empty list.
	VaultItems(ctx context.Context, owner AccountID) ([]VaultRecord, error)

	// UpdateVaultItem replaces the stored item rec.Item.ID with rec. Its
	// owner, kind and CreatedAt stay as created, whatever rec holds. It
	// fails with ErrConflict when another of the owner's items has the name.
	// A task the item names must be stored, on create and update alike.
	UpdateVaultItem(ctx context.Context, rec VaultRecord) error

	// DeleteVaultItem deletes item id.
	DeleteVaultItem(ctx context.Context, id VaultItemID) error
}

// RetiredVaultStore keeps the sealed values that left an account's vault.
type RetiredVaultStore interface {
	// RetireVaultValues keeps sealed, values of owner's that left the
	// vault, as a deleted item's or a replaced value's, or the tokens and
	// client secret of an MCP sign-in that were replaced or dropped, for the
	// output scrubber alone: copies of them may stay on the computer's
	// volumes, which outlive every reset, or with the MCP server. Nothing drops them while owner's account
	// is stored. It fails as CreateVaultItem does for a missing account or
	// values that fail Sealed.Validate.
	RetireVaultValues(ctx context.Context, owner AccountID, sealed Sealed) error

	// RetiredVaultValues returns every value RetireVaultValues kept for
	// owner, in the order it kept them.
	RetiredVaultValues(ctx context.Context, owner AccountID) ([]Sealed, error)
}

// SecureFormStore keeps Secure Form requests and the first closure of each.
// Each request names a stored task, and CreateSecureForm refuses a request
// of a missing one with a storage failure. Whether a request has lapsed is
// the app's to judge; storage only keeps the first closure.
type SecureFormStore interface {
	// CreateSecureForm stores req, waiting. It fails with ErrConflict when
	// req.ID is taken.
	CreateSecureForm(ctx context.Context, req SecureFormRequest) error

	SecureForm(ctx context.Context, id SecureFormID) (SecureFormRecord, error)

	// WaitingSecureForms returns task's requests that have not closed, in the
	// byte order of ID, so a task that ends or resumes closes the ones it no
	// longer waits for. A task with none, stored or not, has an empty list.
	WaitingSecureForms(ctx context.Context, task TaskID) ([]SecureFormRequest, error)

	// CloseSecureForm records c as how request c.ID closed. It fails with
	// ErrConflict when the request closed before, keeping that closure, and
	// with a storage failure when c fails its Validate or names another
	// task.
	CloseSecureForm(ctx context.Context, c SecureFormClosure) error
}
