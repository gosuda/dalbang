package port

import (
	"errors"
	"time"
)

// BotID identifies a bot; like every ID here it is opaque.
type BotID string

// BotStatus says whether a bot takes work.
type BotStatus string

const (
	BotActive BotStatus = "active"
	// BotArchived: the bot keeps its history but takes no messages and no
	// changes.
	BotArchived BotStatus = "archived"
)

// Bot is an assistant an account keeps, with its own conversation and tasks
// on the account's computer.
type Bot struct {
	ID           BotID
	Owner        AccountID
	Name         string
	Avatar       BlobRef // empty: none
	Model        ModelRef
	Instructions string
	Status       BotStatus
	CreatedAt    time.Time
	// Team is the team the bot is shared with, a Team Bot, and empty while
	// it is private. Its owner is a member of that team, which storage
	// enforces.
	Team TeamID
	// TeamBot makes this bot a member's own chat with that Team Bot: it runs
	// on its owner's computer with its owner's vault, rules and cards, and
	// keeps its own transcript, which no other member sees. Its settings are
	// the Team Bot's, which the app copies on every change of them; its
	// memory is the Team Bot's, where what its turns propose waits for the
	// Team Bot's owner. Empty for every other bot. A chat is never shared.
	TeamBot BotID
	// ReadOutside marks a bot whose transcript a retention sweep cut past
	// outside content. A later message can repeat that content without
	// carrying its mark, so every later turn of the bot is tainted as the
	// dropped turn's were (Invariant 5). Only RetentionStore.KeepTaint sets
	// it, and nothing clears it.
	ReadOutside bool
}

// BotSettings are what a bot's owner sets: everything a new bot starts with,
// and everything UpdateBot replaces.
type BotSettings struct {
	Name string
	// Avatar names an image in the blob store; empty means none.
	Avatar       BlobRef
	Model        ModelRef
	Instructions string // may be empty
}

// Instructions go out with every model request, so the cap bounds what they
// cost each turn while leaving room for a page of rules.
const maxInstructionsRunes = 16384

// Validate reports every invalid field; Classify shows the first. Whether
// the deployment offers the model and the blob store holds the avatar are
// for the use case to check.
func (s BotSettings) Validate() error {
	return errors.Join(
		checkName(s.Name),
		s.Model.Validate(),
		checkText("instructions", s.Instructions, maxInstructionsRunes),
	)
}
