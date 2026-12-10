# Slack Socket Mode frames

Each file is one frame as Slack writes it on a Socket Mode connection. The
tests send them through the fake in `internal/fake/slackapi`.

| File | Source | Changes |
|---|---|---|
| `hello.json` | A frame that slack-go/slack v0.36.0 keeps as a test constant in `socketmode/socketmode_test.go` (`EventHello`) | None |
| `disconnect_warning.json` | A frame that slack-go/slack v0.36.0 keeps as a test constant in `socketmode/socketmode_test.go` (`EventDisconnect`) | None |
| `disconnect_refresh_requested.json`, `disconnect_link_disabled.json` | https://docs.slack.dev/apis/events-api/using-socket-mode, "Handle disconnects gracefully" | None |
| `slash_commands.json` | The same page, "Slash commands" | None |
| `events_api_app_mention_recorded.json` | A frame that slack-go/slack v0.36.0 keeps as a test constant in `socketmode/socketmode_test.go` (`EventAppMention`), with its IDs redacted there; that it was captured from Slack is an inference from the redaction | None |
| `events_api_app_mention.json` | https://docs.slack.dev/reference/events/app_mention, "Standard app mention" | Wrapped in the Socket Mode envelope the guide shows; trailing commas removed |
| `events_api_message_im.json` | https://docs.slack.dev/reference/events/message.im | As above |
| `events_api_message_channel.json` | https://docs.slack.dev/reference/events/message | As above |
| `events_api_bot_message_im.json` | https://docs.slack.dev/reference/events/message/bot_message | As above, and `channel` and `channel_type: im` added, which the example leaves out |
| `events_api_message_changed_im.json` | https://docs.slack.dev/reference/events/message/message_changed | As above, and `channel_type: im` added |
| `events_api_file_share_im.json` | https://docs.slack.dev/reference/events/message/file_share | As above, `subtype: file_share` added, which the page names but its example leaves out, and the file's thumbnail and permalink fields left out |
| `events_api_thread_broadcast_im.json` | https://docs.slack.dev/reference/events/message/thread_broadcast | As above, with `channel` and `channel_type: im` of a direct message in place of the example's channel, and the `blocks` left out |
| `events_api_own_reply_im.json` | Built from the fields of the message event page: a message the app's bot user posted with its bot token carries `bot_id` with `user` and no subtype | Not recorded |

The documentation examples are not valid JSON as printed: they carry
trailing commas, which are removed here. The envelope IDs of the wrapped
examples are made up in the form of the guide's.
