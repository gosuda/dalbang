package port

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
// the model they count against. It is the payload of usage.recorded.
//
// It holds no money. Spend is Tokens priced by a table keyed by Model, kept
// apart from the record because prices change; the record keeps the model
// and the counts such a table prices.
//
// shortcut: Input includes Anthropic's cache writes, which cost more than
// other input, so a price table that charges them apart needs a fourth count.
type UsageRecord struct {
	Bot     BotID      `json:"bot_id"`
	Account AccountID  `json:"account_id"`
	Task    TaskID     `json:"task_id"`
	Model   ModelRef   `json:"model"`
	Tokens  TokenUsage `json:"tokens"`
}
