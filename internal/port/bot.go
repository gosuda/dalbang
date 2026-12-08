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
