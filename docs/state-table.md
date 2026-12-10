# Client state table

Every server state the client shows, and what each of its four surfaces
shows for it. The client tests each row once: it feeds the row's server
signal to the client and checks all four surfaces. The signal column names
the exact wire value from [api.md](api.md); a row whose signal the client
cannot observe is a defect in this table.

The surfaces:

- **Sidebar badge**: the badge on the bot's row in the Bot sidebar, or on the
  computer chip at the top of the sidebar for a state of the account's
  computer, which every bot shares.
- **Chat banner**: the banner above the chat of the bot concerned, or of
  every bot for a computer or server state.
- **Live-view overlay**: what covers the live view, at all three sizes:
  status chip, panel (a sheet on a phone) and full screen. "I'm done" stays visible above
  any overlay while the person holds the screen.
- **Notification**: a notification on the device, from the system on the
  desktop apps and from the web app while it is open. Its words go on by
  Web Push and then email as the server escalates the
  [attention](api.md#attention) the row raised, until a device
  acknowledges it. Rows 17, 34, 36 and 37 raise none: only the clients that are
  connected notify of them. The email goes only to a confirmed address, one that the
  operator or an invite named, or that its holder confirmed with a link
  ([Email confirmation](api.md#email-confirmation), rows 45 and 46); an
  account whose holder chose its address and has not confirmed it gets none,
  and its notifications end at the push.
  A client with the bot's chat in front acknowledges at once and notifies
  nothing. "Dismiss" removes a notification the row's earlier state sent,
  as `attention.ended` does on every device.

A dash means the surface shows nothing for the row. Text in quotes is the
English wording; the meaning, not the words, is what a test checks.

| # | State | Server signal | Sidebar badge | Chat banner | Live-view overlay | Notification |
|---|---|---|---|---|---|---|
| 1 | First run | `GET /v1/server` answers `"setup_claimed": false` | The first-run screen replaces the app: no sidebar | - | - | - |
| 2 | Waking | Computer `state` `provisioning` or `booting`, from `GET /v1/computer` or `POST /v1/computer/wake` | Computer chip "Waking" | "Waking your computer. A first wake downloads the desktop and can take a few minutes." | Spinner, "Waking your computer" | - |
| 3 | Cold-boot fallback | Computer `state` `ready` with `"detail": "cold_boot_fallback"` | - | "Your computer restarted instead of resuming. Your files are safe; windows that were open are closed." Dismissible | - | - |
| 4 | Waiting for the screen | Computer `ready`, the screen socket authenticated, and no `resize` frame yet; or the socket closed after an error frame with code `unavailable` | - | - | "Waiting for the screen", with Retry once the socket closed | - |
| 5 | Card waiting | `approval.requested` with no `approval.decided` for its `approval_id` | Bot "Needs attention" | The card: action, target, vault item, Auto Review verdict and reason, taint, time left when `expires_at` is present; Allow once, Always allow (only with `scope`) and Deny | "Needs your approval" strip | "<bot> needs your approval: <action>" |
| 6 | Card expired | `approval.decided` with `"source": "expiry"` | Clears "Needs attention" | The card shows "Expired: the action did not run" | Strip goes | Dismiss |
| 7 | Card decided elsewhere | `approval.decided` with `"source": "person"` for a card this device did not decide | Clears "Needs attention" | The card shows "Allowed on another device", "Always allowed on another device" or "Denied on another device", by `verdict` | Strip goes | Dismiss |
| 8 | Secure Form waiting | `secure_form.requested` with no `secure_form.closed` for its `form_id` | Bot "Needs attention" | "<bot> asks for <name>", the bot's `reason` and the origins, with Open form and Decline | - | "<bot> asks for <name>" |
| 9 | Secure Form closed elsewhere | `secure_form.closed` for a form this device did not answer | Clears "Needs attention" | The prompt shows "Answered on another device", "Declined", "Expired" or "Stopped", by `outcome` | - | Dismiss |
| 10 | Provider down | `task.state_changed` to `blocked` with `"problem": "model"` | Bot "Blocked" | "The model provider is not answering. The task goes on by itself when it does." | - | - |
| 11 | Model failed | `task.state_changed` to `failed` with `"problem": "model"` | Bot "Failed" | "The model refused or kept cutting its answer short. Fix: rephrase the request, or choose another model in the bot's settings." | - | "<bot> could not finish" |
| 12 | Waiting for the computer | `task.state_changed` to `blocked` with `"problem": "computer"` | Bot "Blocked" | "The task waits for your computer. Fix: wake it, or recover it if it failed." with Wake | - | - |
| 13 | Computer lost mid-task | `task.state_changed` to `failed` with `"problem": "computer"` | Bot "Failed" | "The task could not go on without your computer. Fix: recover or wake the computer, then ask again." | - | "<bot> could not finish" |
| 14 | Step limit | `task.state_changed` to `failed` with `"problem": "step_limit"` | Bot "Failed" | "The task used every step a task may take. Fix: ask again with a narrower request." | - | "<bot> could not finish" |
| 15 | Budget reached | `task.state_changed` to `failed` with `"problem": "budget"`; `GET /v1/usage` answers `"reached": true` | Bot "Failed" | "This month's token budget is used up. Fix: tasks run again when the month turns in UTC, or when the operator raises the budget." | - | "<bot> stopped: the monthly budget is used up" |
| 16 | Internal failure | `task.state_changed` to `failed` with `"problem": "internal"` | Bot "Failed" | "Something went wrong on the server. Fix: ask again; if it repeats, give the operator the time it happened." | - | "<bot> could not finish" |
| 17 | Computer failed | Computer `state` `failed` with `failure.cause` and `failure.fix` | Computer chip "Failed" | "Your computer failed while <cause>. Fix: <fix>", with Recover | "Computer failed", the fix and Recover | "Your computer failed" |
| 18 | Disk nearly full | `GET /v1/server/status` answers `"disk": "nearly_full"` | Computer chip warning mark | "The server's disk is nearly full, so hibernating or waking a computer may fail. Fix: tell the operator." | - | - |
| 19 | Voice unavailable | `GET /v1/server/status` answers `"voice": "unavailable"` | - | - ; the microphone button is disabled and says "Voice is not set up on this server" | - | - |
| 20 | Unread | `message.posted` with `"from": "assistant"` whose `seq` is past the last one this device showed | Bot "Unread" | - | - | "<bot>: <first line of the message>" |
| 21 | Screen lost | Computer `ready`, and the screen socket closed without an error frame with code `unavailable` | - | - | "Screen disconnected", what ended the socket and Reconnect, in place of the last picture | - |
| 22 | Routine paused by a limit | `routine.pause_changed` with `paused_by` `run_limit` or `budget`; `GET /v1/bots/{id}/routines` answers the routine with that `paused_by` | Bot "Routine paused" | By `paused_by`: "<routine> is paused: your routines started 300 runs in the last hour. It runs again by itself when the hour's runs fall below that." or "<routine> is paused: this month's token budget is used up. It runs again when the month turns in UTC, or when the operator raises the budget." | - | "<bot>: <routine> is paused" |
| 23 | Routine run failed | `routine.run_finished` with `outcome` `failed`, `failure.cause` and `failure.fix` | Bot "Failed" | "<routine> failed: <cause>. Fix: <fix>", with the run's start time | - | "<bot>: <routine> failed" |
| 24 | MCP server needs sign-in | `GET /v1/mcp-servers` answers a server with `state` `needs_sign_in` | - | On every bot's chat: "<server> needs you to sign in before your bots can use its tools.", with Sign in, which calls `POST /v1/mcp-servers/{id}/connect` and opens its `sign_in_url` | - | - |
| 25 | Memory entry awaiting approval | `memory.proposed` with no `memory.decided` for its `entry_id`; `GET /v1/bots/{id}/memory` answers an entry with `state` `pending` | Bot "Needs attention" | "<proposer> proposed a <kind> for <bot>'s memory: <text>", with Approve and Reject | - | "<bot> has a memory entry to approve" |
| 26 | Webhook key shown once | `POST /v1/bots/{id}/routines` or `PUT /v1/routines/{id}` answers `webhook_keys` | - | A dialog over the routine editor: "Copy this key now. It is shown only once; requests to <endpoint> carry it as `Authorization: Bearer <key>`.", with Copy and Done; closing it drops the key from the client | - | - |
| 27 | MCP server asks a question | `mcp.elicitation_requested` with no `mcp.elicitation_closed` for its `elicitation_id`, and no `tool.finished` of its `task_id` after it | Bot "Needs attention" | By `mode`: `form`: "<server> asks: <message>", the form of `fields`, with Submit and Decline; `url`: "<server> asks you to open <host of url>: <message>", with Open, which opens `url` in the browser, Done and Decline. The message reads as the server's words, not the bot's | - | "<bot>: <server> needs your answer" |
| 28 | MCP question closed elsewhere | `mcp.elicitation_closed`, or the next `tool.finished` of its task, for a question this device did not answer | Clears "Needs attention" | The question shows "Answered on another device", "Declined", "Expired" or "Stopped", by `outcome` | - | Dismiss |
| 29 | Realtime unavailable | `GET /v1/server/status` answers `"voice": "available"` and `"realtime": "unavailable"` | - | - ; the voice screen offers no realtime switch, and its conversations run in `pipeline` | - | - |
| 30 | Voice not answering | The voice socket closes after an error frame with code `unavailable`, or `POST /v1/speech/transcriptions` or `POST /v1/bots/{id}/voice-memos` answers 503 `unavailable` | - | On the voice screen or the composer: the error frame's or answer's message, such as "The speech service is not answering. Typing still works.", with Retry | - | - |
| 31 | Voice conversation | A `state` frame on the voice socket | - | The voice screen shows "Listening", "Thinking" or "Speaking" by `state`, with Stop speaking while a reply plays on the device, which sends `barge_in`, and Stop now while its `task_id` has not ended, which calls `POST /v1/tasks/{id}/stop` | - | - |
| 32 | Spoken line | `voice.transcript` | - | The line in the chat, as said by the person (`from` `user`) or spoken by the bot (`assistant`), marked "Interrupted" when `cut`; on every device of the account, live or from the history | - | - |
| 33 | Card waiting in a conversation | Row 5's signal while the voice socket is open | Bot "Needs attention" | The voice screen shows the card with Allow once, Always allow (only with `scope`) and Deny, and "Say deny, or tap to allow: voice cannot allow". After a `denied` frame for the card it shows "Denied by voice"; other devices show row 7 | "Needs your approval" strip | - |
| 34 | Channel failed | `GET /v1/channels` answers a channel with `state` `failed` and its `problem`; or `channel.state_changed` to `failed` | Bot "Channel failed" | "<bot>'s <service> channel stopped: <problem>. Fix: open the channel's settings, correct it and press Test.", with Open settings | - | "<bot>: the <service> channel stopped" |
| 35 | Channel working again | `channel.state_changed` to `ready` for a channel this device showed failed | Clears "Channel failed" | The banner of row 34 goes | - | Dismiss |
| 36 | Task from a channel | `channel.task_started` | - | Above the task: "This task answers a <service> message from <from>. Replies wait for you as drafts on a card." The sender reads as the service's words, not the bot's or the person's | - | "<bot>: new <service> message from <from>" |
| 37 | Removed from the team | `GET /v1/team` answers `not_found` where it answered a team before | - | "You are no longer in <team>. Your shared bots and skills are private again, and your chats with its Team Bots are archived." Dismissible | - | "You were removed from <team>" |
| 38 | Team Bot no longer shared | A chat's `GET /v1/bots` entry has `status` `archived` and its `team_bot_id`'s Team Bot is not in `GET /v1/team/bots` | Bot "Archived" | On the chat: "<team bot> is no longer shared with your team, so this chat is archived. Its history stays." | - | - |
| 39 | Team policy limits the computer | `GET /v1/team` answers a policy whose `network.mode` is not `allow_all`, or whose `root_commands` is true | Computer chip policy mark | On every bot's chat, by mode: "Your team's computers reach only the sites your team lists." (`allowlist_only`), "...only common package and code sites and the sites your team lists." (`defaults_and_allowlist`) or "...every site but those your team blocks." (`deny_listed`); with `root_commands`: "Bots may ask to run commands as root." Dismissible until the policy changes | - | - |
| 40 | Team deletes old data | `GET /v1/team` answers `retention.messages_days` or `retention.computers_days` above 0 | - | On every bot's chat: "Your team deletes messages older than <n> days" and/or "Your team deletes a computer unused for <n> days, with its files". Dismissible until the policy changes | - | - |
| 41 | Single sign-on failed | The client opens on a return with `sso_error` `unauthenticated`, `expired` or `unavailable` | The sign-in screen replaces the app: no sidebar | By code: "Your organisation's sign-in did not let you in. Ask your team's owner to invite you, or sign in with your password and link your account.", "The sign-in took too long. Start it again." or "Your organisation's sign-in could not be reached. Try again later." | - | - |
| 42 | App sign-in to approve | The web app opened at `/app-sign-in` with a query that passes the checks of [App sign-in](api.md#app-sign-in) | The approval replaces the app, after sign-in when the browser holds no session: "Sign in the dalbang app on this device?", naming the redirect, with Allow and Cancel | - | - | - |
| 43 | Attention ended elsewhere | `attention.ended` for an attention this device did not acknowledge | - | - | - | Dismiss; a message's end dismisses the unread notice only while it shows that message, not a later answer |
| 44 | Link to another server | A `dalbang://open` link whose `server` is not the app's ([Links](api.md#links)) | A dialog over the app: "Open <host>? This app is connected to <other host>.", with Switch and Cancel | - | - | - |
| 45 | Email address unconfirmed | `GET /v1/server/status` answers `"email": "unconfirmed"` | - | - ; Settings says under Email "Not confirmed: dalbang sends no notification email to <address>, so a notification ends at the push." with Send confirmation, which calls `POST /v1/email-confirmations` and then says "Sent to <address>. Open the link in it within an hour." | - | - |
| 46 | Email confirmation link | The web app opened at `/confirm-email` with a token in its fragment ([Email confirmation](api.md#email-confirmation)) | The page replaces the app, with no sign-in: "Confirm this email address for dalbang notifications?", with Confirm and Cancel. Confirm sends the token to `POST /v1/email-confirmations/confirm`, and the page then says "Confirmed <address>. dalbang emails you when a bot needs you and nothing else reached you." The refusals read by `code`: `not_found` "This link was used already, or is not one.", `expired` "This link has lapsed. Ask for a new one in Settings.", `conflict` "This link was for an address the account no longer has. Ask for a new one in Settings." | - | - | - |

The cause words of row 17 are those of `failure.cause`: `provisioning`
reads "being set up", `booting` "starting", `resetting` "resetting" and
`running` "running".

The cause words of row 23 are those of `failure.cause`: `model` reads "the
model refused or kept cutting its answer short", `computer` "the computer
was not there", `step_limit` "it used every step a task may take", `budget`
"this month's token budget is used up", `internal` "something went wrong on
the server", `source` "the watched page or mailbox could not be read" and
`credentials` "the mailbox would not sign in". A memory entry waits
in row 25 when a member's chat with a Team Bot proposes it, for the Team
Bot's owner.
An open voice screen has the bot's chat in front, so row 33 sends no
notification.

The service words of rows 34 to 36 are those of `kind`: `slack` reads
"Slack", `teams` "Teams", `mailbox` "mailbox" and `x` "X". The problem
words of row 34 are those of `problem`: `credentials` reads "the service
refused its credentials", `vault_item` "a vault item it uses is gone or
changed" and `unreachable` "the service could not be reached".
