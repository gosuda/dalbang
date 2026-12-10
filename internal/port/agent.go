package port

import "context"

// Bots are the assistants an account keeps. A bot belongs to the account
// that created it, and only that account reads or changes it: a use case
// given another account's bot fails as for an unknown one, with
// ErrNotFound, so bot IDs reveal nothing. An archived bot can be read but
// not changed: a change fails with ErrConflict.
type Bots interface {
	// CreateBot creates an active bot of p's with s. A model the deployment
	// does not offer, or an avatar the blob store lacks, fails with an
	// *InvalidError for the field model or avatar.
	CreateBot(ctx context.Context, p Principal, s BotSettings) (Bot, error)

	// ListBots returns p's bots, archived ones too, oldest first.
	ListBots(ctx context.Context, p Principal) ([]Bot, error)

	// UpdateBot replaces the settings of p's bot with s and fails as
	// CreateBot does. The task the bot is working on finishes under the old
	// settings.
	UpdateBot(ctx context.Context, p Principal, id BotID, s BotSettings) (Bot, error)

	// ArchiveBot stops the bot's task, as StopTask does, and archives the
	// bot. A Team Bot turns private first, as ShareBot's unsharing does, so
	// no archived bot is shared. Archiving an archived bot returns it as it
	// is.
	ArchiveBot(ctx context.Context, p Principal, id BotID) (Bot, error)
}

// Chat is how a person talks to a bot and follows its work. A use case
// given a bot or task that is not p's fails with ErrNotFound, as Bots does.
type Chat interface {
	// PostMessage posts msg to p's bot and logs message.posted. The message
	// joins the bot's task when one has not ended and starts a new task, as
	// Idle, otherwise; PostMessage returns that task. An archived bot fails
	// with ErrConflict.
	PostMessage(ctx context.Context, p Principal, bot BotID, msg ChatMessage) (TaskID, error)

	// WatchBot sends to send the events of p's bot from.Bot whose Seq is
	// greater than from.After, in Seq order, then each new one as it commits.
	// Each event is send's to keep. WatchBot returns when ctx ends, with its
	// cause; when send fails, with that error; and with ErrUnauthenticated
	// when p's session ends, as LiveView's uses do. No event holds the
	// arguments or the result of a tool call.
	WatchBot(ctx context.Context, p Principal, from BotCursor, send func(Event) error) error

	// StopTask ends p's task now: from any state it has not ended in, it
	// cancels the model call and the tool calls under way, denies the card
	// the task waits on, and moves the task to Done with Stopped set. It
	// returns once that is logged. A task that has ended is left as it is,
	// and StopTask succeeds.
	StopTask(ctx context.Context, p Principal, task TaskID) error
}

// BotCursor is where a watch of a bot's events starts: after the event
// whose Seq is After, 0 for the first.
type BotCursor struct {
	Bot   BotID
	After int64
}

// Approvals is how a person decides the approval cards of their bots.
type Approvals interface {
	// DecideApproval records d on p's card. The first decision logged wins:
	// a card decided already fails with ErrConflict, and one that lapsed
	// fails with ErrExpired, since its lapse denied the call. A card that is
	// not p's fails with ErrNotFound. An always_allow saves d.Scope as an
	// Allow rule of p's in the same transaction, replacing p's oldest Allow
	// rule when p keeps MaxRulesPerKind of them; on a card that offers no
	// always_allow, one without a Scope, it fails with an *InvalidError for
	// verdict.
	DecideApproval(ctx context.Context, p Principal, id ApprovalID, d ApprovalDecision) error
}

// Images is how a client shows the images of p's bots: their avatars and
// the images in their chats. A ref that none of p's bots names fails as an
// unknown one does, with ErrNotFound, so refs reveal nothing across
// accounts.
type Images interface {
	// Image returns the PNG image that ref names.
	Image(ctx context.Context, p Principal, ref BlobRef) ([]byte, error)
}

// Models is how a client learns the models the deployment offers, to choose
// a bot's model.
type Models interface {
	// ListModels returns every model the deployment offers, in the order
	// Model.Offered gives them, so the default model comes first. Every
	// account sees the same list.
	ListModels(ctx context.Context, p Principal) ([]ModelOffer, error)
}
