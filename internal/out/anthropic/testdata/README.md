# Test fixtures

Every `.sse` file here is hand-written. None was recorded from the Anthropic API: this host has no API key. Each follows the streaming event types of github.com/anthropics/anthropic-sdk-go/v2 v2.19.0 (`MessageStreamEventUnion`, `ContentBlockUnion`, `ComputerToolUseBlockUnion`, `CitationsWebSearchResultLocation`) and the Messages streaming documentation. Signatures, encrypted contents and IDs are made-up strings.

| File | What it holds |
| --- | --- |
| `answer.sse` | thinking with a signature, redacted thinking, streamed text, a function call, usage with cache reads and writes, `tool_use` |
| `computer.sse` | a `left_click` call of the computer toolset |
| `search.sse` | a web search, its result, cited text, `pause_turn` |
| `refusal.sse` | text, then `refusal` |
| `end_turn.sse` | text, then `end_turn` |
| `context_window.sse` | text, then `model_context_window_exceeded` |
| `max_tokens.sse` | a function call whose input `max_tokens` cuts off mid-object |
| `overloaded.sse` | an `overloaded_error` event in the middle of the answer |
| `cut.sse` | an answer whose stream ends before `message_stop` |
| `unknown_block.sse` | a code execution result, which no request asks for |
| `unknown_member.sse` | a call of a computer member the toolset does not have |
