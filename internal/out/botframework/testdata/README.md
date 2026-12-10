# Bot Framework fixtures

| File | Source | Changes |
|---|---|---|
| `openidconfiguration.json` | Fetched from https://login.botframework.com/v1/.well-known/openidconfiguration on 2026-12-10 | CR LF made LF |
| `keys.json` | Fetched from https://login.botframework.com/v1/.well-known/keys on 2026-12-10, 786 KB with 223 keys | Cut to three keys of different endorsements: `4vVA0LNqV6XJmHoH_KdIuqyYDPA`, `I8WJahXrrRCH26DrPGgQotYQsIM` (endorses msteams) and `9Hwpyv2ofNYSk_CieH-aaxLgOQE` |
| `message_personal.json` | https://learn.microsoft.com/en-us/microsoftteams/platform/bots/how-to/conversations/conversation-messages, the first example activity | None |
| `event_read_receipt.json` | The same page, the read receipt event | None |
| `message_update.json` | The same page, the edit message event | A narrow no-break space (U+202F) the page puts in its JSON made a space |
| `message_channel_mention.json` | https://learn.microsoft.com/en-us/microsoftteams/platform/bots/how-to/conversations/channel-and-group-conversations, the mention example | `id` added, which the example leaves out and every activity Teams sends carries; it is the message ID the conversation ID names |

The keys are Microsoft's public signing keys. No test can sign with them, so
the tests that read `keys.json` check only that the set parses and that a
token naming one of its keys fails on its signature.
