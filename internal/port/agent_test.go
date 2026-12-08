package port_test

import (
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

func settings(edit func(*port.BotSettings)) port.BotSettings {
	s := port.BotSettings{
		Name:         "Researcher",
		Model:        port.ModelRef{Provider: port.ProviderXAI, ID: "grok-4.7"},
		Instructions: "Cite every page you read.\n\tKeep answers short.",
	}
	edit(&s)

	return s
}

// TestValidate_rejectsTheBadAgentField: the HTTP adapter and every other
// caller rely on these methods for the same input rules, and a client fixes
// its request by the field named.
func TestValidate_rejectsTheBadAgentField(t *testing.T) {
	hangul := func(n int) string { return strings.Repeat("가", n) }

	cases := []struct {
		name  string
		err   error
		field string
	}{
		{"bot settings", settings(func(*port.BotSettings) {}).Validate(), ""},
		{"bot without instructions", settings(func(s *port.BotSettings) { s.Instructions = "" }).Validate(), ""},
		{"bot name blank", settings(func(s *port.BotSettings) { s.Name = " " }).Validate(), "name"},
		{"bot model of an unknown provider", settings(func(s *port.BotSettings) { s.Model.Provider = "mistral" }).Validate(), "model"},
		{"bot model without ID", settings(func(s *port.BotSettings) { s.Model.ID = "" }).Validate(), "model"},
		{"bot model ID with a space", settings(func(s *port.BotSettings) { s.Model.ID = "grok 4.7" }).Validate(), "model"},
		{"bot model ID not ASCII", settings(func(s *port.BotSettings) { s.Model.ID = "그록" }).Validate(), "model"},
		{"bot model ID of 128 bytes", settings(func(s *port.BotSettings) { s.Model.ID = strings.Repeat("g", 128) }).Validate(), ""},
		{"bot model ID of 129 bytes", settings(func(s *port.BotSettings) { s.Model.ID = strings.Repeat("g", 129) }).Validate(), "model"},
		{"bot instructions of 16384 characters", settings(func(s *port.BotSettings) { s.Instructions = hangul(16384) }).Validate(), ""},
		{"bot instructions of 16385 characters", settings(func(s *port.BotSettings) { s.Instructions = hangul(16385) }).Validate(), "instructions"},
		{"bot instructions with escape", settings(func(s *port.BotSettings) { s.Instructions = "a\x1b[2Jb" }).Validate(), "instructions"},

		{"Korean message", port.ChatMessage{Text: "이 페이지의 제목을 알려줘"}.Validate(), ""},
		{"message of 32768 characters", port.ChatMessage{Text: hangul(32768)}.Validate(), ""},
		{"message of 32769 characters", port.ChatMessage{Text: hangul(32769)}.Validate(), "text"},
		{"empty message", port.ChatMessage{}.Validate(), "text"},
		{"message not UTF-8", port.ChatMessage{Text: "a\xffb"}.Validate(), "text"},

		{"allow once", port.ApprovalDecision{Verdict: port.VerdictAllowOnce}.Validate(), ""},
		{"deny", port.ApprovalDecision{Verdict: port.VerdictDeny}.Validate(), ""},
		{"always allow", port.ApprovalDecision{Verdict: "always_allow"}.Validate(), "verdict"},
		{"no verdict", port.ApprovalDecision{}.Validate(), "verdict"},
	}

	for _, tc := range cases {
		if got := rejectedField(t, tc.err); got != tc.field {
			t.Errorf("%s: rejected field %q (%v), want %q", tc.name, got, tc.err, tc.field)
		}
	}
}
