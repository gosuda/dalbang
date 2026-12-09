# dalbang HTTP API

This is the wire contract of the dalbang server for clients: every route of
`/v1`, the two WebSockets, the probes, and the error contract. The
`internal/in/http` package implements it. The screen socket's frame-level
format is documented once, in the comment on `viewScreen` in
[internal/in/http/screen.go](../internal/in/http/screen.go); this document
covers the rest of that socket.

A server started without its vault identity answers every
[Vault](#vault) and [Secure Forms](#secure-forms) route with 503
`unavailable`.

## Conventions

- **Bodies.** Every request and response body is one JSON object in UTF-8,
  except the bytes of [images](#images) and [files](#files),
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
| `forbidden` | 403 | The account may not do this, the WebSocket origin is not trusted, or the computer's desktop user may not reach the file. |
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
  - `cause` is `provisioning`, `booting`, `resetting` or `running` (the
    computer ended by itself while ready).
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

A tool call that needs a person's consent waits for an **approval card**,
which arrives as the event `approval.requested`. The call runs only after
an allow on that card. Rules and Auto Review decide which calls need one.

**Auto Review** is a review of the call, as data, under a fixed prompt, by
the model the server's `auto_review_model` names, or else by the bot's own
model. It reads the call's tool, effect, action, target, taint and exact
arguments. It answers `allow`, `ask` or `deny` with a reason, and its
tokens count toward the account's usage and the task's step limit. It runs
only when its verdict can change the outcome, so not for a call an
Ask-first rule covers or a gated call. A review that fails or answers out of
shape counts as no verdict.

The **decision table**: the first row that holds decides the call. A
_tainted_ call is one planned after the bot read outside content, such as a
page, a file, a screenshot or a command's output.

| Rule match | Effect | Tainted | Auto Review | Outcome |
|---|---|---|---|---|
| Ask-first | any | any | not run | Card |
| any | `gated` | any | not run | Card |
| any | any | any | no verdict | Card |
| any | any | any | `deny` | Denied, without a card |
| any | `external` | yes | `allow` or `ask` | Card |
| Allow | any | any | `allow` or `ask` | Runs |
| none | any | any | `allow` | Runs |
| none | any | any | `ask` | Card that offers `always_allow` |

So an Allow rule answers Auto Review's `ask` ahead of time, but never its
`deny`; the built-in Allow rules for `shell`, `computer`, `browser` and
the home and workspace files mean Auto Review can only deny those calls,
unless an Ask-first rule or pattern asks first, or the call is `external`
and tainted. A gated call runs only on a
person's allow, and a tainted turn never runs an external or gated call
without one. A call the table denies ends with `tool.finished` status
`denied`. The bot's stream carries `review.denied` with Auto Review's
reason for the person, and the model learns only that Auto Review stopped
the call, never the reason, which a tainted turn may have written.

A call is `external` when it can reach the network, and so carry data
out. A `shell` command is `external`. It is `gated`, and asks under the
built-in rule `builtin-ask-gated`, when one of its commands installs
packages (such as `apt install`, `pip install`, `npm i`), deletes
recursively by force (`rm -rf`), pushes with git, or when the line
downloads with `curl` or `wget` and runs a shell or interpreter; the match
reads the words of the line. A `computer` call is `external` when it holds
any input action, and `read` when it only takes screenshots and waits. A
`browser` call that navigates is `external`, and one that shows the active
tab or reads the page is `write`. So `tool.called` reports the effect of
each call, not of its tool. The results of `shell`, `computer` and
`browser` are outside content, so once a bot has read one, each of its
`external` calls asks on a card.

A `computer` call's card lists its actions, with each point in the pixels of
the screenshot the call was planned on. Once allowed, the call runs only if
the screen still shows what that screenshot showed where the call acts, and
anywhere else but for a change as small as a clock's tick; otherwise it answers with a fresh screenshot and runs nothing, and the bot
plans again.

A card raised by a task that a chat message started waits until it is
decided or its task stops, and carries no `expires_at`. A card raised by a
task that background work started, such as a routine or an incoming
message, carries `expires_at`, 30 minutes after it was raised; when it
lapses, it denies the call. A message posted to a task that has not ended
joins it and does not change what started it.

Rules compare a call's target in canonical form, below. A call whose target
has no canonical form, such as a page addressed by IP, always asks.

A `browser` call that navigates acts on the domain of its `url`. One that
shows the active tab or reads the page acts on the page the tab in front
shows when the call is ruled on: the domain of an `http` or `https` page,
and for any other page, such as `about:blank` or a `file:` URL, a target
with no canonical form, so it asks. Its card's `target` names that domain.
Once allowed, the call runs only while the tab stays on that target; if the
tab moved to another, the call fails and the bot sees nothing of the page.

A **rule scope** names the calls a rule covers:

```json
{"tool": "browser", "effect": "external", "target": {"kind": "domain", "value": "example.com"}}
```

- `tool` is a tool name, such as `browser`. Absent means any tool.
- `effect` is `read`, `write`, `external` or `gated`. Absent means any
  effect.
- `target` is absent for any target, or one of these:
  - `{"kind":"domain","value":"example.com"}` covers `example.com` and every
    name under it, such as `mail.example.com`, but not `evilexample.com`.
    The value is lowercase ASCII, with a name outside ASCII in its `xn--`
    form, and no trailing dot.
  - `{"kind":"recipient","value":"bo@example.com"}` covers that address.
    `"@example.com"` covers every address at that domain or a name under it.
    The value is lowercase.
  - `{"kind":"path","value":"/workspace/reports"}` covers that path and
    everything beneath it. The value is absolute and clean, with no `..`,
    `.` or trailing slash. A call's path is compared as the computer
    resolves it, through every symbolic link on the way, so a link cannot
    lead a call past a rule that guards where it lands. A `write_file`
    never follows a link that is the file itself: such a call fails. Nor
    can a hard link: a `files` read of a file with more than one name
    fails, and a `write_file` puts a new file at its path rather than
    write into a file that another name shares. A
    path the computer cannot resolve, such as one in a loop of links, asks
    first, and one that leads out of `/home/ubuntu` and `/workspace`
    fails.
- A scope names at least one of the three. Every scope error is `invalid`,
  with field `tool`, `effect`, `target` or `scope`.

### `POST /v1/approvals/{id}/decision` (auth)

- Request: one of
  - `{"verdict":"allow_once"}`: the call runs, and nothing is saved.
  - `{"verdict":"always_allow","scope":<rule scope>}`: the call runs, and
    the scope is saved as an Allow rule of the caller's. Start from the
    card's `scope` and let the person edit it. Only a card that carries
    `scope` offers this. An account keeps at most 20 Allow rules of its own,
    and a new one at the cap replaces the oldest.
  - `{"verdict":"deny"}`: the call does not run.
- 204, with no body.
- Errors:
  - `conflict`: the card is decided already. The first decision, from any
    device, wins.
  - `expired`: the card lapsed, which denied the call.
  - `not_found`.
  - `invalid`: field `verdict`, including `always_allow` on a card without
    `scope`; or a field of the scope.

## Rules

Every account has dalbang's 20 built-in Allow rules and 20 built-in
Ask-first rules, which no one can change, and up to 20 rules of its own of
each kind. When an Ask-first rule and an Allow rule both cover a call, the
Ask-first rule wins, so an account's own Allow rule never loosens a built-in
Ask-first rule.

A **rule** answer:

```json
{"id": "...", "kind": "ask_first", "scope": <rule scope>, "builtin": true}
```

- `kind` is `allow` or `ask_first`.
- `builtin` is present, as `true`, only on a built-in rule.

### `GET /v1/rules` (auth)

- 200: `{"rules":[<rule>, ...]}`: the built-in rules first, in their fixed
  order, then the caller's own, oldest first.

### `POST /v1/rules` (auth)

- Request: `{"kind":"ask_first","scope":<rule scope>}`.
- 201: the new rule.
- Errors: `conflict` (the caller keeps 20 rules of that kind), `invalid`
  (field `kind` or a field of the scope).

### `PUT /v1/rules/{id}` (auth)

This replaces the kind and scope of one of the caller's rules.

- Request: as for create.
- 200: the rule.
- Errors: `not_found`, `forbidden` (a built-in rule), `conflict` (a move
  into a kind the caller keeps 20 of), `invalid`.

### `DELETE /v1/rules/{id}` (auth)

- 204, with no body.
- Errors: `not_found`, `forbidden` (a built-in rule).

## Vault

The vault keeps what a bot uses without seeing it: logins, payment cards,
contact details, Secure Form values and command variables. **Values are
write-only.** A client sends them on create and update, and no answer,
event or socket ever returns them. A bot uses an item only after its owner
allows the use on a card whose `vault_item` names it. It fills a value into
a page field only when the origin of the frame that holds the field is one
of the item's `origins`, and gives a command variable only to the one
command the card allowed. The server masks every value in what a tool
returns to the bot.

A **vault item** answer:

```json
{
  "id": "...",
  "name": "Shop login",
  "kind": "login",
  "origins": ["https://shop.example.com"],
  "username": "ada@example.com",
  "created_at": "2026-12-08T09:30:00Z",
  "updated_at": "2026-12-08T09:30:00Z"
}
```

- `kind` is `login`, `card`, `contact`, `secure_value` or
  `command_variable`.
- `origins` lists the only origins the item is filled at: every kind but
  `command_variable` has 1 to 20 of them. An origin is `https://host`, with
  `:port` when the port is not 443, the host as a domain target has it; or
  `http://localhost` with an optional port. It has no path.
- `username` is present only on a login.
- `card_last4` is present only on a card: the last four digits of its
  number, the only part of a card ever shown.
- `env_name` is present only on a command variable: the environment
  variable a command gets its value in.

**Vault item input** is the request body of create and update:

```json
{"name": "Shop login", "kind": "login", "origins": ["https://shop.example.com"],
 "username": "ada@example.com", "values": {"password": "..."}}
```

- `name` follows the name rule. Each account's item names are unique.
- `values` holds strings by field. The fields of each kind:

  | kind | fields | needed on create |
  |---|---|---|
  | `login` | `password` | `password` |
  | `card` | `number`, `expiry`, `security_code`, `holder`, `billing_address` | `number` (12 to 19 digits), `expiry` (`MM/YY`) |
  | `contact` | `name`, `address`, `phone`, `email` | at least one |
  | `secure_value` | `value` | `value` |
  | `command_variable` | `value` | `value` (8 bytes or more) |

  Each value is 1 to 4096 bytes of text, with newline and tab as its only
  control characters. A command variable's value is at least 8 bytes: the
  server masks a value in what a command prints only from that length, since
  a mask on a shorter value would tell it.
- `env_name` is needed on a command variable and refused on any other kind.
  It is an uppercase name such as `API_KEY`. A name that steers the shell or
  the loader, such as `PATH`, `HOME` or one that starts with `LD_`, is
  refused.

Every input error is `invalid`, and its `field` is `name`, `kind`,
`origins`, `username`, `env_name`, `values` or `values.<field>`. No
error message quotes a value.

### `GET /v1/vault/items` (auth)

- 200: `{"items":[<vault item>, ...]}`, the caller's saved items by name.

### `POST /v1/vault/items` (auth)

- Request: vault item input.
- 201: the new item.
- Errors: `invalid` (field `name` when the name is taken, by a saved item
  or by a value a running task was given, which no list shows and which
  frees when that task ends).

### `PUT /v1/vault/items/{id}` (auth)

This replaces the name, origins, username and environment name, and each
value the request gives. A value it leaves out stays as it was. The kind
cannot change.

- Request: vault item input, with the item's `kind`.
- 200: the item.
- Errors: `not_found`, `invalid` (field `kind` for another kind, or field
  `name` when the name is taken, as on create).

### `DELETE /v1/vault/items/{id}` (auth)

This deletes the item and its values. A copy of a value may stay in the
computer's files, so the server keeps the values sealed, as it keeps those an
update replaces and those a Secure Form gave one task, only to mask them in
what tools return, for as long as the account exists.

- 204, with no body.
- Errors: `not_found`.

## Secure Forms

When a task needs a value the vault lacks, it asks for it with a **Secure
Form**: the event `secure_form.requested` on the bot's stream. The client
shows a form outside the chat. The person types the values into it, and the
client sends them to the server, which seals them straight into the vault.
The values never enter the chat, the model's context or any event.

1. The bot's stream carries `secure_form.requested`, whose payload is
   `{"form_id","task_id","kind","name","origins"?,"env_name"?,"reason","expires_at"?}`.
   Show `reason` as the bot's words, and `origins`, where the values will
   be filled. `expires_at` is present only for background work, as on a
   card.
2. The person fills the form, then the client sends the answer, or declines.
3. The stream carries `secure_form.closed`:
   `{"form_id","task_id","outcome","item_id"?,"at"}`. `outcome` is
   `submitted`, `declined`, `expired` or `stopped`, and `item_id` is
   present only for `submitted`. The first closure wins, so a form open on
   another device closes too.

### `POST /v1/secure-forms/{id}/answer` (auth)

- Request: `{"username":"...","values":{"password":"..."},"save":true}`.
  `values` holds the fields of the request's `kind`, as on a vault item,
  and needs the fields that create needs. `username` is for a login only.
  With `save` true, the item joins the vault under the request's `name`.
  With `save` false or absent, it serves only the task that asked, appears
  in no list, and is deleted when the task ends.
- 201: the vault item the values made.
- Errors: `not_found`, `conflict` (closed already), `expired`, `invalid`
  (a value vault item input refuses, such as a command variable under 8
  bytes; field `name` when a saved item, or a value another running task was
  given, took the request's name after it was raised).

### `POST /v1/secure-forms/{id}/decline` (auth)

- 204, with no body.
- Errors: `not_found`, `conflict` (closed already), `expired`.

## Usage

### `GET /v1/usage` (auth)

- 200: the caller's use of models this calendar month, in UTC:

  ```json
  {"from": "2026-12-01T00:00:00Z", "to": "2027-01-01T00:00:00Z",
   "tokens": {"input": 120450, "cached_input": 110000, "output": 8120},
   "budget": 5000000, "reached": false}
  ```

  - `input` includes `cached_input`.
  - `budget` is the monthly token budget, `0` for none.
  - `reached` is true once `input` plus `output` reaches `budget`. Until
    the month turns, the caller's tasks then fail with problem `budget`.
    The model calls of one account's tasks, Auto Review's included, run
    one at a time, each checked against the budget first, so a month can
    pass the budget by the tokens of the one call that crossed it, and by
    no more.

## Files

These routes reach the files of the caller's computer under `/home/ubuntu`
and `/workspace`, the two directories that survive a reset, with the rights
of the desktop user. Every route needs the computer `ready`, which it does
not wake, and answers `conflict` otherwise. `path` is a query parameter,
given once: an absolute, clean path that is one of the two directories or
under them, each of its names at most 255 bytes, else `invalid` with field
`path`. No route follows a symbolic
link at any part of the path: a link where the path needs a directory, or a
file to download, answers `conflict`. What the desktop user may not read or
write answers `forbidden`. A transfer may run past the server's 30-second
timeouts as long as it does not stall for 30 seconds.

A **file entry**:

```json
{"path": "/workspace/report.md", "kind": "file", "size": 2048, "mod_time": "2026-12-08T09:30:00Z"}
```

`kind` is `file`, `dir`, `link` or `other`.

### `GET /v1/computer/files?path=<dir>` (auth)

- 200: `{"entries":[<file entry>, ...]}`, the directory's entries by name. An
  entry whose name is not UTF-8 is left out, since no `path` names it.
- Errors: `not_found`, `conflict` (not a directory, or the computer is not
  ready), `forbidden`, `invalid`.

### `GET /v1/computer/files/content?path=<file>` (auth)

- 200: the file's bytes, with `Content-Type: application/octet-stream`,
  `Content-Length`, `Content-Disposition: attachment` naming the file, and
  `X-Content-Type-Options: nosniff`. Errors are JSON, as everywhere.
- Errors: `not_found`, `conflict` (not a regular file, or the computer is
  not ready), `forbidden`, `invalid`.

### `PUT /v1/computer/files/content?path=<file>` (auth)

This writes the request body to the file, replacing what is there unless it
is a directory: a link is replaced, never followed. The desktop user owns
the new file. The file changes at once when the whole body has arrived, so
an upload that fails leaves it as it was.

- Request: the file's bytes, with `Content-Type: application/octet-stream`,
  at most 100 MiB.
- 200: the file entry.
- Errors: `invalid` (field `path`; field `content_type`; field `body` when
  the body is over 100 MiB, which a `Content-Length` over it answers before
  the body is read), `conflict` (a directory at `path`, no directory above
  it, or the computer is not ready), `forbidden`.

## Server

### `GET /v1/server`

This needs no auth, so a client can tell a new instance before anyone signs
in.

- 200: `{"setup_claimed":false}`. A client that finds `false` shows the
  first-run screen, which takes the setup token from the operator log and
  calls [`POST /v1/setup`](#post-v1setup).

### `GET /v1/server/status` (auth)

- 200: `{"voice":"unavailable","disk":"ok"}`.
  - `voice` is `available` when the deployment has a speech endpoint
    configured, and `unavailable` otherwise. This server has no speech
    endpoint to configure, so it answers `unavailable`.
  - `disk` is `nearly_full` when the disk that holds `data_dir`, and with
    it the computers, has less than 10 GiB or less than a tenth of its size
    free to the server's user, so a hibernate or a first wake may fail; `ok`
    otherwise. The server measures it on every request.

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
version 1 but `approval.requested` and `approval.decided`, at version 2. The
server decides which of them a bot's stream carries, so a
client must not rely on any one kind arriving.

| kind | payload |
|---|---|
| `message.posted` | `{"task_id","from","text"}`. `from` is `user` or `assistant`. |
| `task.state_changed` | `{"task_id","from","to","problem"?,"stopped"?}`. See the table below. |
| `tool.called` | `{"task_id","call_id","tool","effect","digest"}`. See the table below. |
| `tool.finished` | `{"task_id","call_id","status","result_bytes"}`. See the table below. |
| `approval.requested` | `{"approval_id","task_id","call_id","tool","digest","action","target","vault_item"?,"review"?,"taint"?,"scope"?,"expires_at"?}`. See the table below. |
| `approval.decided` | `{"approval_id","digest","verdict","source","rule_id"?}`. See the table below. Only the first decision of a card counts. |
| `review.denied` | `{"task_id","call_id","tool","digest","action","target","reason"}`. See the table below. |
| `secure_form.requested` | See [Secure Forms](#secure-forms). |
| `secure_form.closed` | See [Secure Forms](#secure-forms). |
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
| `target` | Where the call acts, written for a person: a domain, a recipient, or a file with its diff. A file write's target is the path, then a line, then one unified diff hunk of the file's text against the text the call writes; for a new file, or one too long to compare, the whole text the call writes. Vault values in it are masked. |
| `vault_item` | The name of the vault item the call would use. Absent when it uses none. |
| `review` | Auto Review's verdict: `{"verdict","reason"}`. `verdict` is `allow`, `ask` or `deny`, and `reason` is the review model's words. Absent when Auto Review did not run. |
| `taint` | Why the turn that planned the call is tainted: the outside content it read, such as a page. Absent when it read none. |
| `scope` | The rule scope an `always_allow` would save. Absent when the card offers no `always_allow`, as when an Ask-first rule raised it. |
| `expires_at` | When the card lapses. Absent for a card that waits until it is decided. |

Show these fields in the card, with the time left when `expires_at` is present. Decide it with
[`POST /v1/approvals/{id}/decision`](#post-v1approvalsiddecision-auth).

#### `review.denied`

Auto Review denied a call: it did not run, raised no card, and ends with
`tool.finished` status `denied`. Show it in the chat.

| Field | Values |
|---|---|
| `action`, `target` | What the call does and where, as a card would say it. A file write's target is its path, without a diff. |
| `reason` | Auto Review's reason, the review model's words. |

#### `approval.decided`

| Field | Values |
|---|---|
| `verdict` | `allow_once`, `always_allow` or `deny`. |
| `rule_id` | The Allow rule an `always_allow` saved. Present only for `always_allow`. |
| `source` | `person`, `expiry`, `stop` or `abandoned`: the server stopped or the task failed while the card waited, so the call can no longer run. |
