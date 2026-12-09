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
  status chip, side panel and full screen. "I'm done" stays visible above
  any overlay while the person holds the screen.
- **Notification**: a desktop or Web Push notification, sent only while no
  client of the account has the bot's chat in front. "Dismiss" removes a
  notification the row's earlier state sent.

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

The cause words of row 17 are those of `failure.cause`: `provisioning`
reads "being set up", `booting` "starting", `resetting` "resetting" and
`running` "running".
