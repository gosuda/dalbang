# dalbang HTTP API

This is the wire contract of the dalbang server for clients: every route of
`/v1`, the two WebSockets, the probes, and the error contract. The
`internal/in/http` package implements it. The screen socket's frame-level
format is documented once, in the comment on `viewScreen` in
[internal/in/http/screen.go](../internal/in/http/screen.go); this document
covers the rest of that socket.

## Conventions

- **Bodies.** Every request and response body is one JSON object in UTF-8,
  with `Content-Type: application/json`. A request body must be one object
  with only the documented fields, at most 1 MiB. Field names are snake_case.
- **Times.** Times are RFC 3339 strings in UTC with up to nanosecond
  precision, such as `"2026-12-08T09:30:15.123456789Z"`.
- **IDs.** Every ID and image ref is an opaque string. Store and compare it,
  and never parse it.
- **Caching.** Every JSON answer carries `Cache-Control: no-store` and
  `X-Content-Type-Options: nosniff`. Images are cached as described under
  [Images](#images).
- **Request ID.** Every answer carries an `X-Request-Id` header. An error
  body repeats it as `request_id`. Quote it when you report a problem.
- **API version.** A client may send `Dalbang-Api: 1`. A request under
  `/v1/` with any other value, or with the header twice, fails with 400
  `invalid`, field `api`, which means the client must update. Without the
  header, a request passes.
- **Authentication.** A route marked *auth* needs
  `Authorization: Bearer <access_token>`. The scheme ignores letter case.
  A missing, unknown or revoked token answers 401 `unauthenticated`. An
  expired token answers 410 `expired`: refresh the session and retry. Both
  401 answers carry `WWW-Authenticate: Bearer`.
- **Methods.** A known path called with another method answers 400
  `invalid`, field `method`, with an `Allow` header that lists the
  methods it serves, such as `GET, POST`. An unknown path answers 404
  `not_found`.

## Errors

Every failure has this body:

```json
{"code": "invalid", "message": "name: must not be blank", "field": "name", "request_id": "..."}
```

`field` is present only for `invalid` and names the request field to fix.
`message` is text to show a person; branch only on `code`.

| code | status | meaning |
|---|---|---|
| `invalid` | 400 | A field, the body, the method or the API version is wrong. `field` names it. |
| `unauthenticated` | 401 | No valid session. Sign in again. |
| `forbidden` | 403 | The account may not do this, or the WebSocket origin is not trusted. |
| `not_found` | 404 | No such thing, or it is not the caller's. The two answers are the same, so IDs reveal nothing. |
| `conflict` | 409 | The current state does not allow this, or the data exists already. |
| `setup_claimed` | 409 | The instance is set up already. |
| `expired` | 410 | The token, invite, lease or approval card has expired. |
| `rate_limited` | 429 | Too many attempts. Wait, then retry. |
| `unavailable` | 503 | The server cannot serve now: storage, shutdown, or a computer that does not answer. Retry later. A server without a computer backend answers every computer route with this code and a message that names the fix. |
| `internal` | 500 | A server fault. The server log holds the cause under `request_id`. |

A client must treat an unknown code like `internal`.

## Probes and version

| Route | Answer |
|---|---|
| `GET /healthz` | 200 `{"status":"ok"}` while the process runs. |
| `GET /readyz` | 200 `{"status":"ok"}` when storage is reachable and migrated, else 503 `unavailable`. |
| `GET /v1/version` | 200 `{"server":"v1.2.3","api":1}`. `server` is the build version; `api` is the wire version that `Dalbang-Api` must match. |

## Accounts and sessions

A **session** answer has this shape:

```json
{
  "access_token": "...",
  "access_expires_at": "2026-12-08T10:30:00Z",
  "refresh_token": "...",
  "refresh_expires_at": "2027-01-07T09:30:00Z"
}
```

The access token lasts 1 hour and goes in `Authorization`. The refresh token
lasts 30 days and rotates on every refresh. Keep both secret. A refresh token
that is used a second time revokes the whole session.

Field rules:

- `email` is a bare address, such as `ada@example.com`, at most 254 bytes.
- `name` is non-blank text of at most 100 characters, with no control
  characters.
- A new `password` has 15 to 256 characters. Sign-in accepts 1 to 256.

### `POST /v1/setup`

This claims a new instance and creates its first admin. The setup token comes
from the operator log.

- Request: `{"token":"...","email":"...","name":"...","password":"..."}`
- 201: a session.
- Errors: `unauthenticated` for a wrong token, `setup_claimed`, `invalid`.

### `POST /v1/sessions`

This signs in.

- Request: `{"email":"...","password":"..."}`
- 201: a session.
- Errors: `unauthenticated` for an unknown email or a wrong password,
  `rate_limited`, `invalid`.

### `POST /v1/sessions/refresh`

This rotates the tokens.

- Request: `{"refresh_token":"..."}`
- 200: a new session. The old refresh token stops working.
- Errors: `expired` (sign in again), `unauthenticated` (unknown, revoked
  or reused).

### `DELETE /v1/sessions/current` (auth)

This signs out. Both tokens stop working, and every WebSocket of the session
ends.

- 204, with no body.
- Errors: `unauthenticated` when the session was revoked already.

### `GET /v1/me` (auth)

- 200: `{"id":"...","email":"...","name":"...","role":"admin","created_at":"..."}`.
  `role` is `admin` or `member`.

### `POST /v1/invites` (auth, admin only)

This invites one person.

- Request: `{"email":"bo@example.com","role":"member"}`. `email` is
  optional. An empty or absent email lets whoever holds the code accept.
- 201:
  `{"id":"...","code":"...","email":"bo@example.com","role":"member","expires_at":"...","created_by":"<account id>"}`.
  `email` is absent when none was given. The invite lasts 7 days. `code`
  appears only in this answer.
- Errors: `forbidden` for a member, `invalid`.

### `POST /v1/invites/accept`

This creates an account from an invite and signs it in.

- Request: `{"code":"...","email":"...","name":"...","password":"..."}`
- 201: a session.
- Errors:
  - `not_found`: an unknown code.
  - `expired`: the invite has expired.
  - `conflict`: the invite is used already, or the email has an account.
  - `forbidden`: the invite names another email. Letter case is ignored.
  - `invalid`.

## Computer

Each account has one computer. A **computer status** answer:

```json
{"state":"ready","since":"2026-12-08T09:30:00Z","detail":"cold_boot_fallback"}
{"state":"failed","since":"...","failure":{"cause":"booting","fix":"free memory on the host"}}
{"state":"absent"}
```

- `state` is one of: `absent` (never woken), `provisioning`, `booting`,
  `ready`, `hibernated`, `resetting`, `failed` or `destroyed`.
- `since` is when the computer entered `state`. It is absent for
  `absent`.
- `detail` is present only as `cold_boot_fallback`. It means the computer
  woke from hibernation by a cold boot: the files are intact, but open
  windows are gone.
- `failure` is present only for `failed`:
  - `cause` is `provisioning`, `booting` or `resetting`.
  - `fix` tells the operator what to do before a recover.

All of these routes need auth and answer 200 with a computer status. A change
of state runs to its end on the server. The request waits up to 10 minutes,
because a first wake pulls the desktop image. A client that gives up waiting
can poll `GET /v1/computer`.

| Route | Does | Allowed from |
|---|---|---|
| `GET /v1/computer` | Reads the status. | Any state. |
| `POST /v1/computer/wake` | Brings the computer to `ready`. A wake that finds another change under way waits for it. | `absent`, `hibernated`, `ready` (as is). |
| `POST /v1/computer/hibernate` | Saves the computer and stops it. | `ready`, `hibernated` (as is). |
| `POST /v1/computer/reset` | Drops the root filesystem and boots cold. Files under `/home/ubuntu` and `/workspace` stay. | `ready`, `hibernated`. |
| `POST /v1/computer/recover` | Redoes the step that failed. | `failed`. |

Errors:

- `conflict`: the state does not allow the change.
- `unavailable`: no computer backend, or the server is shutting down.

A step that fails is not an error: the answer is 200 with `state` `failed`.

### `GET /v1/computer/screen` (WebSocket)

This socket streams the live screen and takes input under the screen lease.
Its handshake, authentication, session-bound lifetime, frames, limits and
close codes are in the comment on `viewScreen` in
[screen.go](../internal/in/http/screen.go). The rules below are shared with
the events socket, and are restated here for reference:

- **Origin.** A browser's `Origin` must equal the server's public origin,
  or the answer is 403 `forbidden` before the upgrade. Non-browser clients,
  such as `dart:io`, send no `Origin` and pass.
- **No token in the URL.**
  1. Within 5 seconds of the upgrade, send
     `{"type":"auth","access_token":"..."}` as a text frame.
  2. A refused token gets an error frame with `reply_to` `"auth"`, then
     a close.
- **Session lifetime.** The socket lives as long as the session, not as
  long as the access token. When the session ends, the server sends an error
  frame with code `unauthenticated` and closes with status 1008.
- **Error frames.** An error frame has the shape
  `{"type":"error","reply_to":"...","code":"...","message":"...","field":"...","request_id":"..."}`.
  The codes are those of the table above.
- **Close status after an error frame:**
  - 1000 for `conflict`.
  - 1011 for `internal`.
  - 1013 for `unavailable`.
  - 1008 for every other code.
- **Pings.** The server pings every 15 seconds. It closes a socket whose
  client has not answered a ping within 10 seconds, and one that has not
  taken a frame within 10 seconds. `dart:io` and browsers answer pings
  themselves, but only while the client reads the socket.

## Bots

A bot is an assistant of one account. Only its owner sees or changes it. A
bot, task or approval card of another account answers `not_found`, exactly
as an unknown one does.

A **bot** answer:

```json
{
  "id": "...",
  "owner": "<account id>",
  "name": "Scout",
  "avatar": "sha256-...",
  "model": {"provider": "anthropic", "id": "claude-opus-5-5"},
  "instructions": "Answer in Korean.",
  "status": "active",
  "created_at": "2026-12-08T09:30:00Z"
}
```

- `avatar` is absent when the bot has none. Fetch it from
  [Images](#images).
- `status` is `active` or `archived`. An archived bot keeps its history,
  but takes no messages and no changes.

**Bot settings** are the request body of create and update:

```json
{"name": "Scout", "avatar": "", "model": {"provider": "xai", "id": "grok-5"}, "instructions": ""}
```

- `name` follows the name rule.
- `avatar` is an image ref, or `""` or absent for none. It must name an
  image of at most 4 MiB that the caller's bots' tasks made, such as a
  screenshot or a generated image of a tool result.
- `model` must be one of [`GET /v1/models`](#get-v1models-auth):
  - `provider` is `xai`, `openai` or `anthropic`.
  - `id` has 1 to 128 printable ASCII characters, without spaces.
- `instructions` may be empty, and has at most 16384 characters. Newline
  and tab are the only control characters it may hold.

Every settings error is `invalid`, and its `field` is `name`, `model`,
`avatar` or `instructions`. A model the deployment does not offer and an
avatar that is not an image of the caller's fail as `model` and `avatar`.
An image of another account fails as one that does not exist.

### `GET /v1/models` (auth)

- 200: the models the deployment offers: its default model first, then the
  others in its configured order. Every account sees the same list:

  ```json
  {"models": [
    {"model": {"provider": "xai", "id": "grok-5"}, "image_input": true, "computer": true,
     "search": {"web": true, "x": true}}
  ]}
  ```

  - `image_input`: the model reads images.
  - `computer`: the model can use the computer.
  - `search`: the searches the provider runs itself. `web` searches the
    web, and `x` searches posts on X.

### `GET /v1/bots` (auth)

- 200: `{"bots":[<bot>, ...]}`. It lists the caller's bots, archived ones
  too, oldest first. With no bots, the list is `[]`.

### `POST /v1/bots` (auth)

- Request: bot settings.
- 201: the new bot, `active`.
- Errors: `invalid`.

### `PUT /v1/bots/{id}` (auth)

This replaces every setting. Send the whole settings object. A task already
running finishes under the old settings.

- Request: bot settings.
- 200: the bot.
- Errors: `not_found`, `conflict` (archived), `invalid`.

### `POST /v1/bots/{id}/archive` (auth)

This stops the bot's task, as a stop does, and archives the bot. Archiving an
archived bot returns it unchanged.

- 200: the bot, `archived`.
- Errors: `not_found`.

## Chat and tasks

A **task** is the bot's work, from the message that starts it to its end. A
message posted while the bot's task has not ended joins that task. Otherwise
it starts a new one.

### `POST /v1/bots/{id}/messages` (auth)

- Request: `{"text":"..."}`. The text is non-empty, at most 32768
  characters, with newline and tab as its only control characters.
- 201: `{"task_id":"..."}`, the task the message joined or started.
- Errors: `not_found`, `conflict` (archived bot), `invalid` (field
  `text`).

The message, and everything the bot does with it, arrive on the
[events socket](#get-v1botsidevents-websocket).

### `POST /v1/tasks/{id}/stop` (auth)

This ends the task now. It cancels the model call and the tool calls under
way, denies the card the task waits on, and moves the task to `done` with
`stopped` set. Stopping a task that has ended succeeds and changes nothing.

- 204, with no body.
- Errors: `not_found`.

## Approvals

A tool call with an effect that needs a person's consent waits for an
**approval card**, which arrives as the event `approval.requested`. The call
runs only after `allow_once` on that card. A card that lapses at its
`expires_at` denies the call.

### `POST /v1/approvals/{id}/decision` (auth)

- Request: `{"verdict":"allow_once"}` or `{"verdict":"deny"}`.
- 204, with no body.
- Errors:
  - `conflict`: the card is decided already. The first decision, from any
    device, wins.
  - `expired`: the card lapsed, which denied the call.
  - `not_found`.
  - `invalid`: field `verdict`.

## Images

### `GET /v1/images/{ref}` (auth)

This returns an image that the caller's bots name. A ref that none of the
caller's bots names answers `not_found`, and so does an image that another
account's tasks made. Today only a bot's `avatar` carries a ref. No route
uploads an image yet, so a client sends `""` as `avatar`.

- 200: the PNG bytes, with these headers:
  - `Content-Type: image/png`
  - `Content-Length`
  - `Cache-Control: private, max-age=31536000, immutable`
  - `X-Content-Type-Options: nosniff`
- A ref always names the same bytes, so a client may cache an image for a
  year under its ref. `Range` requests are served too.
- Errors: `not_found`, as a JSON error body.

## `GET /v1/bots/{id}/events` (WebSocket)

This socket streams the events of one of the caller's bots. Its origin rule,
auth message, session lifetime, error frames, pings and close statuses are
those of the screen socket.

### Connect

1. Open `GET /v1/bots/{id}/events?after=<seq>`. `after` is the last
   `seq` the client has, or absent or `0` for the whole history. A value
   that is not one whole number of 0 or more answers 400 `invalid`, field
   `after`, before the upgrade.
2. Send `{"type":"auth","access_token":"..."}` within 5 seconds. A message
   longer than 4 KiB closes the socket with status 1009.
3. Send no more messages. Any text or binary message gets an error frame
   with code `invalid`, field `frame`, and a close. Control frames, such as
   the pong to a server ping, are fine.

### Event frames

The server sends every event whose `seq` is greater than `after`, in
`seq` order, then each new event as it commits. Each event is a text frame:

```json
{"type": "event", "seq": 42, "id": "...", "kind": "message.posted", "kind_version": 1,
 "time": "2026-12-08T09:30:00Z",
 "payload": {"task_id": "...", "from": "assistant", "text": "..."}}
```

`seq` increases in commit order. To resume without a gap, save the largest
`seq` and reconnect with it as `after`.

### Endings

- **Bot not found.** A bot that is unknown or not the caller's gets an
  error frame with code `not_found`, then a close with status 1008.
- **Session ends.** An ended session gets code `unauthenticated` and status
  1008. Sign in, then reconnect.
- **Other errors.** These close with the status that the screen socket's
  rules give their code.

### Payloads

Decode `payload` by `kind` and `kind_version` together. A client skips a
kind or a version it does not know. No payload holds a tool call's arguments
or result.

The table lists the kinds that the server defines about a bot's work, each at
version 1. The server decides which of them a bot's stream carries, so a
client must not rely on any one kind arriving.

| kind | payload |
|---|---|
| `message.posted` | `{"task_id","from","text"}`. `from` is `user` or `assistant`. |
| `task.state_changed` | `{"task_id","from","to","problem"?,"stopped"?}`. See the table below. |
| `tool.called` | `{"task_id","call_id","tool","effect","digest"}`. See the table below. |
| `tool.finished` | `{"task_id","call_id","status","result_bytes"}`. See the table below. |
| `approval.requested` | `{"approval_id","task_id","call_id","tool","digest","action","target","expires_at"}`. See the table below. |
| `approval.decided` | `{"approval_id","digest","verdict","source"}`. See the table below. Only the first decision of a card counts. |
| `usage.recorded` | `{"bot_id","account_id","task_id","model":{"provider","id"},"tokens":{"input","cached_input","output"}}`. `input` includes `cached_input`. |

#### `task.state_changed`

| Field | Values |
|---|---|
| `from`, `to` | `idle`, `thinking`, `working`, `waiting`, `blocked`, `done` or `failed`. |
| `problem` | Present exactly when `to` is `blocked` or `failed`: `model`, `computer`, `step_limit`, `budget` or `internal`. |
| `stopped` | `true` on a `done` that its owner stopped. |

A task in `done` or `failed` has ended.

#### `tool.called`

| Field | Values |
|---|---|
| `effect` | `read`, `write`, `external` or `gated`. |
| `digest` | 64 lowercase hex characters that identify the call. |

#### `tool.finished`

`status` is `succeeded`, `failed` or `denied`.

#### `approval.requested`

| Field | Values |
|---|---|
| `action` | What the call does, written for a person. |
| `target` | Where the call acts: a domain, a recipient or a file. |

Show these fields in the card. Decide it with
[`POST /v1/approvals/{id}/decision`](#post-v1approvalsiddecision-auth).

#### `approval.decided`

| Field | Values |
|---|---|
| `verdict` | `allow_once` or `deny`. |
| `source` | `person`, `expiry`, `stop` or `abandoned`: the server stopped or the task failed while the card waited, so the call can no longer run. |
