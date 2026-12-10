package port

import (
	"context"
	"time"
)

// TokenUsage counts the tokens of one model answer. As a ModelEvent it counts
// the answer so far, so the last one a stream yields is the answer's total.
type TokenUsage struct {
	// Input counts every input token, read from the provider's prompt cache
	// or not. Anthropic reports cache reads and writes apart from its
	// input_tokens; both are added in here.
	Input int64 `json:"input"`
	// CachedInput is the part of Input read from the prompt cache, which
	// costs less.
	CachedInput int64 `json:"cached_input"`
	// Output counts every output token, reasoning included.
	Output int64 `json:"output"`
}

// UsageRecord is the tokens of one model call, with the bot, the account and
// the model they count against. It is the payload of usage.recorded. The
// call is a turn of the bot's task Task or a call of the voice
// conversation Session: a reply of a realtime conversation, which spends
// tokens before it hands any task over, or a pipeline conversation's check
// of whether the person's words stop the task or deny its card. A record
// names exactly one of them.
//
// It holds no money. Spend is Tokens priced by a table keyed by Model, kept
// apart from the record because prices change; the record keeps the model
// and the counts such a table prices.
//
// shortcut: Input includes Anthropic's cache writes, which cost more than
// other input, so a price table that charges them apart needs a fourth count.
type UsageRecord struct {
	Bot     BotID          `json:"bot_id"`
	Account AccountID      `json:"account_id"`
	Task    TaskID         `json:"task_id,omitempty"`
	Session VoiceSessionID `json:"session_id,omitempty"`
	Model   ModelRef       `json:"model"`
	Tokens  TokenUsage     `json:"tokens"`
}

// TokenBudget is the most tokens one account's bots may use in a calendar
// month, as the deployment sets it; 0 means no budget. It counts Input and
// Output of every UsageRecord, cached input included, since every token
// counts against the provider's bill and its rate limits alike. An
// account's month can pass it by the tokens of one task's model call, the
// one that crossed it, and of the voice conversations' calls under way
// then, and by no more: a task's calls take turns, and a conversation
// checks the budget before each of its own.
type TokenBudget int64

// Validate rejects a negative budget.
func (b TokenBudget) Validate() error {
	if b < 0 {
		return &InvalidError{Field: "monthly_token_budget", Reason: "must be 0 for none, or positive"}
	}

	return nil
}

// Reached reports whether used, an account's tokens of the month so far,
// has reached b, after which none of the account's tasks may call a model
// that month. No budget is never reached.
func (b TokenBudget) Reached(used TokenUsage) bool {
	return b > 0 && used.Input+used.Output >= int64(b)
}

// UsageMonth returns the calendar month that holds t, as the half-open range
// [start, end) a budget sums over. Months are UTC, so every account's month
// turns at one instant and a server's time zone changes nothing.
func UsageMonth(t time.Time) (start, end time.Time) {
	y, m, _ := t.UTC().Date()
	start = time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)

	return start, start.AddDate(0, 1, 0)
}

// UsageSummary is one account's use of models in the current calendar
// month, as UsageMonth gives it, against its budget.
type UsageSummary struct {
	From, To time.Time
	Tokens   TokenUsage
	Budget   TokenBudget
	// Reached is Budget.Reached(Tokens): the account's tasks call no model
	// until the month turns.
	Reached bool
}

// Usage is how a person follows what their bots spend.
type Usage interface {
	// UsageSummary returns p's account's usage this month.
	UsageSummary(ctx context.Context, p Principal) (UsageSummary, error)
}
