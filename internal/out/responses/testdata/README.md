# Responses API stream fixtures

Every file here is hand-written, not recorded. No provider API key exists on
the machine these were written on, so none of them came from a live OpenAI or
xAI endpoint.

Each `.sse` file is one server-sent event stream of `POST /v1/responses` with
`"stream": true`. The event and item shapes follow:

- the types of `github.com/openai/openai-go/v4` v4.3.0, package `responses`
  (`ResponseStreamEventUnion`, `ResponseOutputItemUnion`, `ComputerActionUnion`,
  `ResponseUsage`, `ResponseError`);
- xAI's documentation for what the SDK does not cover: X search arrives as a
  `custom_tool_call` whose `call_id` starts with `xs_`, and a citation is a
  `url_citation` annotation whose `title` is the citation's number
  (https://docs.grok.com/developers/tools/tool-usage-details.md and
  https://docs.grok.com/developers/tools/citations.md).

| File | Provider | What it holds |
|---|---|---|
| `text.sse` | OpenAI | Reasoning, a web search call, and a message with text deltas and a URL citation |
| `function_call.sse` | xAI | Reasoning with summary events, and a function call with argument deltas |
| `computer_call.sse` | OpenAI | A computer call with a batch of actions, one of them at x = 0 |
| `incomplete.sse` | OpenAI | A message cut short by `max_output_tokens` |
| `refusal.sse` | OpenAI | A message whose content is a refusal |
| `x_search.sse` | xAI | An X search call, a web search call, and a message citing a post |
| `cut.sse` | OpenAI | A stream that ends after one delta, with no event ending the answer |
| `failed.sse` | OpenAI | A delta, then `response.failed` with `server_error` |
| `error_event.sse` | OpenAI | An `error` event with `invalid_prompt` |

`cut.sse` stops early on purpose: it stands for a connection that drops mid-answer.
