# dalbang HTTP API

This is the wire contract of the dalbang server for clients: every route of
`/v1`, the page route `/p/{id}`, the [app sign-in](#app-sign-in) page
`/app-sign-in`, the [email confirmation](#email-confirmation) page
`/confirm-email`, the [links](#links), the two WebSockets, the probes, and the error contract. The
`internal/in/http` package implements it. The screen socket's frame-level
format is documented once, in the comment on `viewScreen` in
[internal/in/http/screen.go](../internal/in/http/screen.go); this document
covers the rest of that socket.

A server started without its vault identity answers every
[Vault](#vault), [Secure Forms](#secure-forms) and
[MCP servers](#mcp-servers) route with 503 `unavailable`.

## Conventions

- **Bodies.** Every request and response body is one JSON object in UTF-8,
  except the bytes of [images](#images) and [files](#files), the
  recordings of [voice](#voice), a webhook's request body, the HTML of
  pages and of the
  [MCP sign-in landing page](#get-v1mcpoauthcallback-no-auth), and the form
  body and OAuth answers of
  [`POST /v1/app-sign-in/token`](#post-v1app-sign-intoken), with
  `Content-Type: application/json`. A request body must be one object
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
| `sso_domain` | 409 | A team's single sign-on owns the address: either the address asked for is in its email domain, and its holder signs in there, or the account is one that sign-on created, whose address follows the provider. |
| `expired` | 410 | The token, invite, lease or approval card has expired. |
| `rate_limited` | 429 | Too many attempts. Wait, then retry. |
| `unavailable` | 503 | The server cannot serve now: storage, shutdown, or a computer that does not answer. Retry later. A server without a computer backend answers every computer route with this code and a message that names the fix, and so does a server without a speech endpoint every voice route. |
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
- 201: a session. The operator, who holds the token, named the admin's
  address, so the server counts it as confirmed and mails it (see
  [Email confirmation](#email-confirmation)).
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

### `POST /v1/invites` (auth)

This invites one person. An admin invites onto the server; a team's owner
or manager invites into its team.

- Request: `{"email":"bo@example.com","role":"member"}`. `email` is
  optional. An empty or absent email lets whoever holds the code accept.
  The email also decides notification email: an invite confirms the address
  it names, and the holder of an invite that names none chooses an address
  that stays unconfirmed until its holder confirms it (see
  [Email confirmation](#email-confirmation)).
  `team_role`, `manager` or `member`, places the holder into the
  caller's team with that role; it needs `role` `member`. The holder
  joins on `POST /v1/invites/accept`, or with an account it has already
  through `POST /v1/teams/join`.
- 201:
  `{"id":"...","code":"...","email":"bo@example.com","role":"member","expires_at":"...","created_by":"<account id>"}`.
  `email` is absent when none was given. A team invite adds
  `"team_id"` and `"team_role"`. The invite lasts 7 days. `code`
  appears only in this answer.
- Errors: `forbidden` for a member, or for a `team_role` the caller's
  team role may not give, `invalid`.

### `POST /v1/invites/accept`

This creates an account from an invite and signs it in.

- Request: `{"code":"...","email":"...","name":"...","password":"..."}`
- 201: a session.
- Errors:
  - `not_found`: an unknown code.
  - `expired`: the invite has expired.
  - `conflict`: the invite is used already, or the email has an account,
    or the invite places into a team where its creator may no longer
    give its `team_role`.
  - `forbidden`: the invite names another email. Letter case is ignored.
  - `invalid`.

## Email confirmation

The server mails notifications only to a **confirmed** address: the first
admin's, which the operator named with the setup token, the one an invite
names, and any other once its holder opens a link the server mailed to it. The
holder of an invite that names none chooses an address that nothing confirms,
which could be anyone's, so the server mails it that link and nothing else
(see [Attention](#attention) for what a confirmed address gets).

1. The account asks with
   [`POST /v1/email-confirmations`](#post-v1email-confirmations-auth). The
   server stores the hash of a random token of 256 bits, never the token, and
   mails the account's address one email. Its words are the server's own and
   name only the server's public origin, never the account or anything a
   person chose. It holds the link `<public_origin>/confirm-email#<token>`.
2. The link opens the web app at `/confirm-email`, which reads the token from
   the fragment, so no server log or Referer header holds it. Opening the
   link changes nothing, since mail scanners open links: the page asks "Confirm
   this email address for dalbang notifications?", and only its Confirm sends
   the token to
   [`POST /v1/email-confirmations/confirm`](#post-v1email-confirmationsconfirm).
   The page needs no session: the person may be on a device that holds none.
3. The link works once and for 1 hour. At most 3 links wait for one account
   and, counted apart, for one address, whichever accounts asked, so the
   relay cannot be used to spam: a link counts until it is followed or lapses,
   also after its account has left the address, which a round of accounts or
   addresses cannot get around. A server without a mail relay or without
   `public_origin` cannot mail the link, and answers `email: "unavailable"`
   to an unconfirmed address.

Changing an address ([`PUT /v1/me/email`](#put-v1meemail-auth)) clears its
confirmation, and no link mailed for the old address confirms the new one. The
server logs `account.email_changed` and `account.email_confirmed`. The address
a team's [single sign-on](#single-sign-on) moves an account to keeps the
confirmation, since the provider verified it.

### `PUT /v1/me/email` (auth)

This replaces the caller's address, which is also what the caller signs in
with.

- Request: `{"email":"ada@example.com","password":"..."}`. `password` is the
  caller's own, since the address is where the server sends its notifications.
- 200: the account, as [`GET /v1/me`](#get-v1me-auth) answers. The address is
  unconfirmed, whoever named the old one. The address the account has already,
  in any ASCII letter case, changes nothing: the account keeps the spelling it
  has, and its confirmation stays.
- Errors: `invalid` for a bad email, and with field `password` for a wrong
  password, which counts as a failed sign-in: after 5 within 15 minutes,
  `rate_limited` answers every try, the right password too, until the oldest
  failure leaves the window; `conflict` when another account has the address,
  in any ASCII letter case; `sso_domain` when the address is in the email
  domain of a team's [single sign-on](#single-sign-on), whose first sign-in
  for it creates its holder's account, and for an account that sign-on
  created, whose address follows its provider. That answer comes before the
  password is checked, so it counts as no failed sign-in, and its `message`
  says the address follows the provider.

### `POST /v1/email-confirmations` (auth)

This mails the caller's address the link that confirms it. It takes no body.

- 204, with no body.
- Errors: `conflict` when the address is confirmed already; `rate_limited`
  while 3 links wait for the account or for its address; `unavailable` when
  the server has no relay or no `public_origin`, with a message that names
  the fix, or when the relay does not take the mail, and then no link waits.

### `POST /v1/email-confirmations/confirm`

This follows a link and needs no session.

- Request: `{"token":"..."}`, the fragment of the link.
- 200: `{"email":"ada@example.com"}`, the address, now confirmed. A link
  followed again after it confirmed answers `not_found`.
- Errors: `not_found` for an unknown or spent link; `expired` for one past its
  hour; `conflict` for one mailed to an address the account has left;
  `invalid` for a token that cannot be one. Whatever the answer, the link is
  spent.

## App sign-in

The desktop and mobile apps sign in through the system browser, with dalbang
as the authorization server of its own apps (OAuth 2.0 for native apps, RFC
8252, with PKCE S256, RFC 7636). The person signs in to the web app in that
browser as anywhere else, approves the app, and the app exchanges the code
the browser brings back for a session of its own. The password never passes
through the app. External identity providers are not part of this flow.

**Redirect URIs.** Exactly two forms are accepted, and anything else is
refused before any redirect:

| Build | `redirect_uri` |
|---|---|
| Android, iOS, macOS (`flutter_appauth`) | `org.gosuda.dalbang:/oauth/callback`. The scheme is not `dalbang:`: AppAuth's Android receiver claims every URI of its scheme, and `dalbang:` belongs to [links](#links). |
| Windows, Linux | `http://127.0.0.1:<port>/oauth/callback` or `http://[::1]:<port>/oauth/callback`, on the port the app listens on for this one redirect, 1 to 65535 without a leading zero. `localhost` is refused. |

**The flow.**

1. The app makes a code verifier of 43 to 128 unreserved characters and
   opens `<server>/app-sign-in?response_type=code&client_id=dalbang&redirect_uri=<uri>&code_challenge=<S256 challenge>&code_challenge_method=S256&state=<state>`
   in the system browser. The server answers that path with the web app.
2. The web app checks the query and ignores parameters it does not know,
   such as the `nonce` and `scope` AppAuth may add. A missing or refused
   `redirect_uri` shows an error and redirects nowhere. Any other bad parameter, such as a
   `code_challenge_method` other than `S256` or a `client_id` other than
   `dalbang`, redirects to `redirect_uri` with `error=invalid_request`
   and the `state`.
3. The web app signs the person in if it holds no session, then asks:
   "Sign in the dalbang app on this device?", naming the redirect: "the
   dalbang app" for the scheme, "an app on this computer at port <port>" for
   loopback. Cancel redirects with `error=access_denied` and the `state`.
4. Allow calls [`POST /v1/app-sign-in/codes`](#post-v1app-sign-incodes-auth)
   and redirects to `redirect_uri` with `code` and the `state`.
5. The app checks `state`, then calls
   [`POST /v1/app-sign-in/token`](#post-v1app-sign-intoken) with the code
   and its verifier.
6. From then on the app is a client like any other: it refreshes with
   [`POST /v1/sessions/refresh`](#post-v1sessionsrefresh) and signs out with
   [`DELETE /v1/sessions/current`](#delete-v1sessionscurrent-auth). It keeps
   the refresh token, with the address of the server that issued it, in the
   system's secure storage and nowhere else, replaces it with each refresh,
   and deletes it when the person signs out or the server refuses it. A later
   launch refreshes that session instead of opening the browser. It asks for
   a sign-in when the device keeps none, the server refuses the token, or the
   server cannot be reached; only a refusal deletes the kept session. The web
   app keeps no session.

### `POST /v1/app-sign-in/codes` (auth)

This approves the app sign-in that the browser shows, for the caller's
account.

- Request: `{"redirect_uri":"...","code_challenge":"..."}`.
  `code_challenge` is the 43-character unpadded base64url SHA-256 of the
  verifier.
- 201: `{"code":"..."}`. The code carries at least 128 random bits, works
  once, and lapses after 5 minutes. The server keeps only its hash, and
  deletes it once it lapses.
- Errors: `invalid`, field `redirect_uri` or `code_challenge`;
  `rate_limited` when 10 codes of the account wait for their exchange.

### `POST /v1/app-sign-in/token`

This exchanges a code for a session. It speaks OAuth's token endpoint
format (RFC 6749 section 4.1.3), so AppAuth can call it, and needs no auth.

- Request: `Content-Type: application/x-www-form-urlencoded`, with
  `grant_type=authorization_code`, `code`, `redirect_uri`,
  `client_id=dalbang` and `code_verifier`. Other parameters are
  ignored.
- 200:
  `{"access_token":"...","token_type":"Bearer","expires_in":3600,"refresh_token":"...","access_expires_at":"...","refresh_expires_at":"..."}`,
  a [session](#accounts-and-sessions) with OAuth's two extra fields. The
  server logs `session.started`.
- Errors use OAuth's body, `{"error":"<code>"}`, not the
  [error contract](#errors):
  - 400 `invalid_grant`: the code is unknown, spent, lapsed, or its
    verifier or `redirect_uri` does not match. Any exchange of a code
    spends it, so a wrong verifier cannot be retried.
  - 400 `invalid_request`: a missing or malformed parameter. A malformed
    `code_verifier` or `redirect_uri` spends the code too. A request
    refused for its `grant_type` or `client_id` exchanges nothing and
    leaves the code.
  - 400 `unsupported_grant_type`: any other `grant_type`, such as
    `refresh_token`.
  - 401 `invalid_client`: a `client_id` other than `dalbang`.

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
| `POST /v1/computer/wake` | Brings the computer to `ready`. A wake that finds another change under way waits for it. A wake of a `destroyed` computer provisions a new one with empty files. | `absent`, `hibernated`, `destroyed`, `ready` (as is). |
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
- `team_id` is present on a [Team Bot](#team-bots), and `team_bot_id` on a
  member's chat with one, naming that Team Bot. A chat's settings are the
  Team Bot's: updating a chat fails with `conflict`.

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

This stops the bot's task, as a stop does, and archives the bot. A Team Bot
is made private first, as `{"shared":false}` does, so every chat with it is
archived too and no archived bot stays shared. Archiving an archived bot
returns it unchanged.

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
| any | `write` of the bot's [memory](#memory) | yes | `allow` or `ask` | Card |
| Allow | any | any | `allow` or `ask` | Runs |
| none | any | any | `allow` | Runs |
| none | any | any | `ask` | Card that offers `always_allow` |

So an Allow rule answers Auto Review's `ask` ahead of time, but never its
`deny`; the built-in Allow rules for `shell`, `computer`, `browser` and
the home and workspace files mean Auto Review can only deny those calls,
unless an Ask-first rule or pattern asks first, or the call is `external`
and tainted. A gated call runs only on a
person's allow, and a tainted turn never runs an external or gated call,
or a change to the bot's memory, without one. A call the table denies ends with `tool.finished` status
`denied`. The bot's stream carries `review.denied` with Auto Review's
reason for the person, and the model learns only that Auto Review stopped
the call, never the reason, which a tainted turn may have written.

A call is `external` when it can reach the network, and so carry data
out. A `shell` command is `external`. It is `gated`, and asks under the
built-in rule `builtin-ask-gated`, when one of its commands installs
packages (such as `apt install`, `pip install`, `npm i`), deletes
recursively by force (`rm -rf`), pushes with git, or when the line
downloads with `curl` or `wget` and runs a shell or interpreter; the match
reads the words of the line. A `shell` command with `as_root`, which only
a team whose policy sets `root_commands` gets, is always `gated`. A `computer` call is `external` when it holds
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

Every card carries `expires_at`. A task that a chat message started raises
cards that lapse 30 days after, the shortest retention period, so a card
nobody decides cannot hold its task open past what a team's retention
promises. A task that background work started, such as a routine or an
incoming message, raises cards that lapse 30 minutes after. A card that
lapses denies the call. A message posted to a task that has not ended joins
it and does not change what started it.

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

- `tool` is a tool name, such as `browser`, of at most 64 letters,
  digits, `_` and `-`. Absent means any tool.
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
  a mask on a shorter value would tell it. A command that names a command
  variable saved shorter, before the server refused such values, fails
  without running. Only a fill takes a shorter value: a routine's mailbox
  and an MCP server's token item refuse one.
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
   be filled. `expires_at` is set as on a card.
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
    pass the budget by the tokens of the one call that crossed it, and of
    the [voice](#voice) conversations' calls under way then, which check
    the budget before each of their own, and by no more.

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

- 200: `{"voice":"available","realtime":"unavailable","disk":"ok","push":"available","push_key":"...","email":"unavailable"}`.
  - `voice` is `available` when the deployment has a speech endpoint
    configured, and `unavailable` otherwise. Every [voice](#voice) route
    needs it.
  - `realtime` is `available` when the deployment has a realtime model
    configured too, and `unavailable` otherwise. A `realtime`
    conversation needs it.
  - `disk` is `nearly_full` when the disk that holds `data_dir`, and with
    it the computers, has less than 10 GiB or less than a tenth of its size
    free to the server's user, so a hibernate or a first wake may fail; `ok`
    otherwise. The server measures it on every request.
  - `push` is `available` when `public_origin` is an https origin, with
    built-in ACME or behind a reverse proxy, since browsers offer Web Push
    only to secure origins; `unavailable` otherwise.
  - `push_key` is present exactly when `push` is `available`: the
    server's VAPID public key, the uncompressed P-256 point in unpadded
    base64url, to pass to `PushManager.subscribe` as
    `applicationServerKey`. Each server makes its own once and keeps it.
  - `email` is `available` when the operator configured an SMTP relay for
    notification email and the caller's address is confirmed, so the server
    mails it (see [Attention](#attention)); `unconfirmed` when the address is
    not, and the server can mail the link that confirms it: it has a relay and
    a `public_origin` (see [Email confirmation](#email-confirmation)); and
    `unavailable` otherwise.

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

## Memory

Each bot has a memory: entries its owner's turns wrote through the bot's
memory tools, `remember`, `update_memory` and `forget`, which go into
the context of every later turn of the bot, routine runs included. The chat
shows each change as the tool's `tool.called` and `tool.finished`. A
tainted turn's change waits for a card, and an entry it writes is
`untrusted`. Only an `active` entry goes into a turn: every preference and
rule and the newest `work_log`, then the newest other entries while their
text stays within 16000 characters. The owner reads, edits, decides and
deletes entries here; nothing else writes them.

An entry that a person other than the bot's owner proposes, as a member of a
team that shares the bot, waits `pending` until the owner approves it
(`active`) or rejects it (`rejected`): a chat with a Team Bot writes its
`remember` calls to the Team Bot this way. Every other entry starts
`active`.

A **memory entry** answer:

```json
{
  "id": "...",
  "bot_id": "...",
  "kind": "preference",
  "text": "Write reports in Korean.",
  "source": {"kind": "tool_call", "task_id": "...", "call_id": "..."},
  "proposed_by": "<account id>",
  "state": "active",
  "untrusted": true,
  "created_at": "2026-12-09T09:30:00Z",
  "updated_at": "2026-12-09T09:30:00Z"
}
```

- `kind` is `preference`, `rule`, `fact` or `work_log`.
- `source` is the turn the text came from: `kind` `chat` for a person's
  message in task `task_id`, or `tool_call` for the result of call
  `call_id` of that task.
- `state` is `pending`, `active` or `rejected`.
- `untrusted` is present, as `true`, on an entry that a turn which read
  outside content wrote. Its text may come from a page or a mail, so a turn
  that reads it is tainted, as a turn that reads the page is. Every
  entry a member's chat proposes carries it, since every chat turn is
  tainted, and approving the entry keeps it, so the Team Bot owner's own
  turns that read it are tainted too. Editing the entry clears the mark.

**Memory input** is the request body of an edit:
`{"kind":"fact","text":"..."}`. `text` is 1 to 1000 characters, with
newline and tab as its only control characters. A bot keeps at most 200
pending and active entries.

### `GET /v1/bots/{id}/memory` (auth)

- 200: `{"entries":[<memory entry>, ...]}`, every state, oldest first.
- Errors: `not_found`.

### `PUT /v1/memory/{id}` (auth)

This replaces the kind and text of an entry and clears `untrusted`.

- Request: memory input.
- 200: the entry.
- Errors: `not_found`, `conflict` (the bot is archived), `invalid` (field
  `kind` or `text`).

### `POST /v1/memory/{id}/decision` (auth)

- Request: `{"verdict":"approve"}` or `{"verdict":"reject"}`.
- 200: the entry, `active` or `rejected`. The bot's stream carries
  `memory.decided`.
- Errors: `not_found`, `conflict` (the entry is not `pending`: the first
  decision stands), `invalid` (field `verdict`).

### `DELETE /v1/memory/{id}` (auth)

- 204, with no body.
- Errors: `not_found`.

## Routines

A routine is work a bot does by itself when one of its triggers fires. Each
run is a background task, which starts with the routine's instructions as
its message. Its approval cards and Secure Forms lapse after 30 minutes, as
every background task's do. A run starts no task while the bot has a task
that has not ended; the run is then `skipped`.

Limits:

- A bot keeps at most 50 routines, and a routine 1 to 8 triggers.
- A routine starts at most one run every 5 minutes.
- An account's routines start at most 300 runs in any hour. A deleted
  routine's runs still count.
- A Test counts against both limits, as any run does.

A run that a limit refuses is `skipped`. Once the account's routines reach
300 runs in the hour, or the owner's monthly token budget is used up, the
server pauses each routine that fires, with `paused_by` `run_limit` or
`budget`. Such a routine resumes by itself when the hour's runs fall below
300, or the month turns in UTC, or the operator raises the budget.

A **routine** answer:

```json
{
  "id": "...",
  "bot_id": "...",
  "name": "Morning brief",
  "instructions": "Summarize what changed overnight.",
  "triggers": [<trigger>, ...],
  "paused_by": "budget",
  "created_at": "2026-12-09T09:30:00Z",
  "updated_at": "2026-12-09T09:30:00Z"
}
```

- `paused_by` is `owner`, `run_limit` or `budget`, and absent while the
  routine runs.

A **trigger** is one object with `id`, `kind` and the fields of its kind.
`checked_at` is present on a page watch or email trigger that has checked
its source at least once.

| kind | fields |
|---|---|
| `schedule` | `syntax`: `cron` or `rrule`. `rule`: five crontab fields, such as `0 9 * * 1-5`, or an RFC 5545 RRULE value without the `RRULE:` name, such as `FREQ=WEEKLY;BYDAY=MO;BYHOUR=9;BYMINUTE=0`; at most 512 bytes. `time_zone`: an IANA name, such as `Asia/Seoul` or `UTC`, in which the rule is read. |
| `webhook` | `endpoint`: the path to fire it at, `/v1/hooks/<trigger id>`. Its key is in no answer but the one that made the trigger. |
| `page_watch` | `url`: an `https` URL without user name, password or fragment. `every_minutes`: 15 or more. `change`: `text` (the page's readable text differs from the last check), `appears` or `disappears` (`text` is in the page now and was not, or the other way round). `text`: the phrase, only for `appears` and `disappears`. |
| `email` | `mailbox_item`: the ID of a `login` vault item whose `origins` list `https://<host>`. `host`: the IMAP server's lowercase domain name. `port`: its TLS port, usually 993. `folder`: such as `INBOX`. `from` (optional): an address or `@domain` the sender must match. `subject_contains` (optional): text the subject must hold, ignoring letter case. |

The server signs in to the mailbox with the item's username and password,
over TLS, and to no host the item does not list. Choosing the item is the
owner's allow of that use; the password reaches no model and no answer. A
server started without its vault identity refuses a routine with an email
trigger with `unavailable`.

When triggers fire:

- A schedule fires at the times its rule names while the server runs. A
  time the server was down for does not fire later, and a restart never
  fires one time twice. An RRULE counts from the minute the routine was
  made, so it has no `DTSTART`, and it ends with `UNTIL`, not `COUNT`. A
  rule may name at most one time a minute. `BYSETPOS` needs `FREQ`
  `WEEKLY`, `MONTHLY` or `YEARLY`; the `INTERVAL` of an `HOURLY` or
  `MINUTELY` rule divides a day and reaches a time its `BYHOUR` and
  `BYMINUTE` name; a `DAILY` rule with an `INTERVAL` above 1 names no
  days with `BYMONTH`, `BYWEEKNO`, `BYYEARDAY`, `BYMONTHDAY` or `BYDAY`;
  `BYEASTER` is refused.
- A page watch checks its page `every_minutes` after its last check, a
  restart included. Its first check only marks how the page reads. A change
  of link or image addresses, or of spacing, is not a change of its text.
- An email trigger reads its folder every 5 minutes, at most 20 new
  messages a time, and fires one run with those that pass its filter. Its
  first read only marks where the folder stands, so mail already there
  starts nothing; so does a folder whose UIDVALIDITY changed. Messages of
  a run that a limit, a pause or a busy bot skipped are not given again.
- A page watch or email trigger whose source cannot be read fails one run,
  with `source` or `credentials`, and stays quiet until a check succeeds.
- A last firing or check stamped more than a minute after the server's
  clock, as by a clock that ran ahead and was set right since, counts as
  long ago, so the trigger is due at once.
- Nothing fires for an archived bot.

Page text, mail and a webhook's body are outside content: the run gets them
as the result of a `routine_input` call that the server writes into the
bot's transcript, never as a message. A run that reads them is tainted, so
it asks before every call that can reach the network.

**Routine input** is the request body of create and update:

```json
{"name": "Morning brief", "instructions": "...", "paused": false,
 "triggers": [{"kind": "schedule", "syntax": "cron", "rule": "0 9 * * 1-5", "time_zone": "Asia/Seoul"},
              {"id": "<trigger id>", "kind": "webhook"}]}
```

- `name` follows the name rule. `instructions` has 1 to 32768 characters.
- A trigger with an `id` is one the routine has, and keeps its webhook key
  and what it last saw; its other fields replace the old ones. A trigger
  without one is new, and a new webhook gets a new key.
- `paused` `true` pauses the routine as `owner`; `false` resumes it from
  any pause.

Every input error is `invalid`, and its `field` is `name`,
`instructions`, `triggers`, `trigger` for a trigger with a field its kind
does not have, or `trigger.<field>`, such as `trigger.rule` for a rule the
scheduler cannot read, `trigger.mailbox_item` for an item that is not a
login listing the host or whose password is shorter than 8 bytes, too
short to keep out of the bot's view, or `trigger.kind` for an update that changes the
kind of a trigger it names by `id`.

A **routine answer with keys** is the answer of create and update:

```json
{"routine": <routine>, "webhook_keys": [{"trigger_id": "...", "key": "..."}]}
```

`webhook_keys` holds the key of each webhook trigger the request made,
and is absent when it made none. **This is the only time a key is shown.**
The server keeps only its hash; a lost key is replaced by removing the
trigger and adding a new one.

A **run** answer:

```json
{
  "id": "...",
  "routine_id": "...",
  "trigger_id": "...",
  "test": true,
  "task_id": "...",
  "started_at": "2026-12-09T09:30:00Z",
  "ended_at": "2026-12-09T09:31:10Z",
  "outcome": "failed",
  "failure": {"cause": "credentials", "fix": "..."},
  "skip": "min_gap"
}
```

- `trigger_id` is absent on a Test, and `test` is present, as `true`,
  only on one.
- `task_id` is absent when the run started no task.
- `ended_at` is absent while the run is `running`.
- `outcome` is `running`, `succeeded`, `stopped`, `failed` or
  `skipped`.
- `failure` is present exactly for `failed`. `cause` is a task problem,
  `model`, `computer`, `step_limit`, `budget` or `internal`, or one that
  failed the run before its task: `source` (the page or mailbox could not
  be read) or `credentials` (the mailbox item is gone, does not list the
  host, holds a password shorter than 8 bytes, too short to keep out of the
  bot's view, or the server refused its sign-in). `fix` says what to do, for a
  person.
- `skip` is present exactly for `skipped`: `min_gap`, `run_limit`,
  `budget`, `bot_busy` or `paused`.

### `GET /v1/bots/{id}/routines` (auth)

- 200: `{"routines":[<routine>, ...]}`, oldest first.
- Errors: `not_found`.

### `POST /v1/bots/{id}/routines` (auth)

- Request: routine input.
- 201: the routine answer with keys.
- Errors: `not_found`, `conflict` (the bot is archived, or keeps 50
  routines), `invalid`, `unavailable` (an email trigger on a server without
  its vault identity).

### `PUT /v1/routines/{id}` (auth)

- Request: routine input.
- 200: the routine answer with keys.
- Errors: as for create, and `invalid` (field `trigger.id`) for an `id`
  the routine does not have.

### `DELETE /v1/routines/{id}` (auth)

This deletes the routine and its triggers; its history goes with it. A run
under way goes on to its end. One that fails then raises no `routine_failed`
attention, having no routine to name; the task's own `task_failed` attention
tells the owner.

- 204, with no body.
- Errors: `not_found`, `conflict` (the bot is archived).

### `POST /v1/routines/{id}/test` (auth)

This runs the routine now, paused or not, as a run marked `test`.

- 201: the run, `running`.
- Errors: `not_found`, `rate_limited` (the routine ran less than 5 minutes
  ago, or the account's routines ran 300 times this hour), `conflict` (the
  bot is archived, has a task that has not ended, or its owner's budget is
  used up). A refused Test leaves no run.

### `GET /v1/routines/{id}/runs?limit=<n>` (auth)

- 200: `{"runs":[<run>, ...]}`, newest first, at most `limit`: 1 to 100,
  20 when absent.
- Errors: `not_found`, `invalid` (field `limit`).

### `POST /v1/hooks/{trigger_id}`

This fires a webhook trigger. It needs no session: the trigger's key goes in
`Authorization: Bearer <key>`. The body may be any bytes of at most 64 KiB,
of any content type; the run gets it as outside content.

- 202: `{"run_id":"...","outcome":"running"}`, or `"outcome":"skipped"`
  with `"skip"` when a limit, a pause or a busy bot kept it from starting
  a task. A request less than 5 minutes after a run of the same trigger
  that was skipped for the same reason stores no run and logs no event: it
  answers that run.
- Errors: `unauthenticated` (no key, an unknown trigger or a wrong key
  answer the same), `invalid` (field `body`, over 64 KiB), `conflict`
  (the routine's bot is archived).

## Skills

Each account keeps a private library of skills: named instructions, with
files, that the account's bots load through a tool when a task needs them.
A bot sees each skill's `name` and `description` and loads the rest on
demand.

A **skill** answer:

```json
{
  "id": "...",
  "name": "weekly-report",
  "description": "Use when asked for the weekly report.",
  "instructions": "# Weekly report\n...",
  "files": [{"path": "templates/report.md", "bytes": 120}],
  "team_id": "...",
  "created_at": "2026-12-09T09:30:00Z",
  "updated_at": "2026-12-09T09:30:00Z"
}
```

- `team_id` is present only on a skill published to the owner's
  [team](#teams).
- `GET /v1/skills/{id}` adds `content` to each file.

**Skill input** is the request body of create and update:

```json
{"name": "weekly-report", "description": "...", "instructions": "...",
 "files": [{"path": "templates/report.md", "content": "..."}]}
```

- `name` is lowercase letters and digits in words joined by single
  hyphens, at most 64 bytes, unique in the caller's library.
- `description` has 1 to 1024 characters, `instructions` 1 to 65536.
- The skill routes take a request body of up to 8 MiB, which holds the
  largest skill input; every other route keeps the 1 MiB cap.
- `files` holds at most 16 text files. `path` is a clean relative path of
  letters, digits, `.`, `_`, `-` and `/`, at most 255 bytes, with no
  `.` or `..` part; each path once. `content` is at most 256 KiB, with
  newline and tab as its only control characters. An update replaces every
  file.

Every input error is `invalid`, and its `field` is `name`,
`description`, `instructions`, `files`, `files.path` or
`files.content`.

### `GET /v1/skills` (auth)

- 200: `{"skills":[<skill>, ...]}`, by name.

### `GET /v1/skills/{id}` (auth)

- 200: the skill, each file with its `content`.
- Errors: `not_found`.

### `POST /v1/skills` (auth)

- Request: skill input.
- 201: the skill.
- Errors: `conflict` (the name is taken), `invalid`.

### `PUT /v1/skills/{id}` (auth)

- Request: skill input.
- 200: the skill.
- Errors: `not_found`, `conflict` (the name is taken), `invalid`.

### `DELETE /v1/skills/{id}` (auth)

- 204, with no body.
- Errors: `not_found`.

### `POST /v1/skills/{id}/publish` (auth)

- Request: `{"team_id":"..."}` names the caller's team, or `{"team_id":""}`
  makes the skill private again.
- 200: the skill.
- Errors: `not_found`, including a team that is not the caller's.

## Teams

A **team** is an organisation of accounts on one server. An account is in
at most one team, with one **role** there: `owner`, `manager` or `member`.
Every team keeps at least one owner. The instance admin creates teams, lists
them (each team's ID, name and whether it has a sign-in provider, so the
admin finds the way back to the provider) and sets their sign-in provider;
an admin who is not in a team reads none of its data. A team, member, Team Bot or skill of another team answers
`not_found`, exactly as an unknown one does, whatever the caller's role.

What each role may do is one table, which the server applies to every
route of this section; the column says who may call each route:

| Route | Owner | Manager | Member | Account in no team | Instance admin, not in the team |
|---|---|---|---|---|---|
| `POST /v1/teams` | - | - | - | - | yes |
| `GET /v1/teams` | - | - | - | - | yes |
| `GET /v1/team` | yes | yes | yes | `not_found` | `not_found` |
| `PUT /v1/teams/{id}/policy` | yes | `forbidden` | `forbidden` | `not_found` | `not_found` |
| `GET /v1/teams/{id}/members` | yes | yes | yes | `not_found` | `not_found` |
| `PUT /v1/teams/{id}/members/{account_id}` | yes | members only | `forbidden` | `not_found` | `not_found` |
| `DELETE /v1/teams/{id}/members/{account_id}` | yes | members only, and itself | itself | `not_found` | `not_found` |
| `GET /v1/teams/{id}/audit` | yes | yes | `forbidden` | `not_found` | `not_found` |
| `POST /v1/teams/join` | `conflict` | `conflict` | `conflict` | yes | yes |
| `POST /v1/invites` with `team_role` | yes | yes | `forbidden` | `forbidden` | `forbidden` |
| `PUT /v1/teams/{id}/sso`, `DELETE /v1/teams/{id}/sso` | `forbidden` unless admin | `forbidden` unless admin | `forbidden` unless admin | `forbidden` unless admin | yes |
| `POST /v1/bots/{id}/share` | own bots | own bots | own bots | `not_found` | `not_found` |
| `GET /v1/team/bots`, `POST /v1/team/bots/{id}/chat` | yes | yes | yes | `not_found` | `not_found` |
| `GET /v1/team/skills`, `POST /v1/skills/{id}/publish` | yes | yes | yes | `not_found` | `not_found` |

"Members only" means a manager may change or remove an account whose role
is `member`, and may set no role but `member`; it cannot touch an owner or
another manager. A `-` is `forbidden`.

A **team** answer:

```json
{
  "id": "...",
  "name": "Research",
  "policy": {
    "network": {"mode": "defaults_and_allowlist", "rules": ["*.example.com", "203.0.113.0/24"]},
    "root_commands": false,
    "retention": {"messages_days": 90, "computers_days": 0},
    "action_recording": true
  },
  "created_at": "2026-12-10T09:30:00Z"
}
```

A **member** answer:
`{"account_id":"...","email":"bo@example.com","name":"Bo","role":"manager","since":"..."}`.

**Policy** rules:

- `network.mode` is one of:
  - `allow_all`: every public destination. `rules` must be empty. A new
    team and an account in no team have this mode.
  - `deny_listed`: every public destination but those `rules` match.
  - `defaults_and_allowlist`: the package registries and code hosts of
    Ubuntu, Launchpad's PPAs, PyPI, npm, Go, crates.io and GitHub, plus
    those `rules` match.
  - `allowlist_only`: only those `rules` match; at least one rule.
- A mode governs the traffic of the team's computers alone. What the server
  itself requests for a bot, through the fetch tool, MCP servers, mailboxes and
  channels, and from the speech and model providers, is not under it.
- In every mode a computer reaches no private, loopback, link-local,
  multicast, carrier-grade NAT, benchmarking, NAT64 or 6to4 address, but a
  private one the server's operator lists in `computers.lan_allowlist` (the
  README's configuration table) and the mode admits, and sends no UDP but its
  DNS queries, which the sandbox answers itself: it refuses a query for a name
  that the mode could admit no connection by, which is a name a host rule
  matches under `deny_listed`, and a name no host rule matches under
  `allowlist_only` and `defaults_and_allowlist` when no prefix rule is set. A
  team's rules never put a
  private address in reach: under `allowlist_only` a listed address still
  needs a rule that matches it, and under `deny_listed` a rule that matches
  it refuses it.
- A rule is a CIDR prefix in canonical form, such as `203.0.113.0/24`, or
  a host name, such as `example.com`, which matches that name alone, or
  `*.example.com`, which matches every name below it. A name matches a
  connection whose TLS server name or HTTP `Host` is that name and resolves,
  on the server, to the address the connection goes to; other connections
  match only prefixes. So under `deny_listed` a host name rule stops only
  connections that send that name: one that sends none, or reaches the
  address another way, passes, and only a prefix stops an address. At most
  200 rules, each once.
- `root_commands` lets the team's bots run shell commands as root: the
  `shell` tool then takes `as_root`. Every such command asks a person
  first, whatever the rules and Auto Review say, and its card never offers
  `always_allow`. A computer that started while the team allowed no root
  commands runs none until it starts again.
- `retention.messages_days` deletes, once a day, from every bot of the
  team's members, chats with Team Bots included, the transcript messages,
  the bot's events, the messages its channels received, whether a task took
  them up or they still wait, and its [attentions](#attention) that ended,
  whose words repeat those of its answers and cards, older than the period.
  A bot with a task under way
  waits for the next day; a task waits on a card 30 days at most, since a
  card lapses by then. A deletion ends just before a user message, so a
  conversation never opens with an answer or a tool result, and a few
  messages past the period can stay until a later day. A bot whose deleted
  messages held outside content, such as a page or another member's skill,
  stays tainted, since the messages it keeps may repeat that content. The
  images that only deleted messages showed go with them. While any team deletes messages,
  the server also deletes, once a day, the stored images and files that
  nothing names any more, once they are a day old, but not those a task
  under way made and has not named yet. Every server also deletes, once a day, the single sign-on
  flows and grants that lapsed unused. With the telemetry export on, no
  event goes before the export has sent it. Each sweep that deleted anything logs `retention.swept` to
  the team's audit log.
- `retention.computers_days` destroys a member's computer and its files once
  no task of the member's bots has started, and the computer has not
  changed state, for the period, and never while a task of the member's is
  open; a pass runs when the server starts and every day after. The
  computer becomes `destroyed`, and its next wake provisions a new one
  with empty files. Each period is `0` (keep) or 30 to 365. Deleted
  data cannot come back.
- `action_recording` sends a record of every tool call of the team's bots,
  how it ended and the decision that allowed or refused it, to the
  operator's OpenTelemetry collector. Records hold no arguments, results or
  message text.
- A change to `network` or `root_commands` reaches each member's computer
  when it next starts: wake it from `absent` or `hibernated`, reset it, or
  recover it. A computer runs under the policy it started with.

Every policy error is `invalid`, and its `field` is `network.mode`,
`network.rules`, `retention.messages_days` or `retention.computers_days`.

### `POST /v1/teams` (auth, admin only)

- Request: `{"name":"Research","owner_id":"<account id>"}`.
- 201: the team, with the default policy. The owner becomes its `owner`.
- Errors: `forbidden` for a member, `not_found` for an unknown account,
  `conflict` when the account is in a team already, `invalid`.

### `GET /v1/teams` (auth, admin only)

This lists every team, so the admin finds the team whose sign-in provider
it sets or removes (`PUT` and `DELETE /v1/teams/{id}/sso`) without being in
the team. It shows nothing else of a team: no member, bot, skill, policy or
audit event.

- 200: `{"teams":[{"id":"<team id>","name":"Research","has_sso_provider":true}, ...]}`,
  oldest team first.
- Errors: `forbidden` for every caller but the instance admin, whatever its
  team role.

### `GET /v1/team` (auth)

- 200: `{"team":<team>,"membership":<member>}` for the caller's team.
- Errors: `not_found` when the caller is in no team.

### `PUT /v1/teams/{id}/policy` (auth)

- Request: `{"name":"Research","policy":<policy>}`. This replaces both.
- 200: the team.
- Errors: `not_found`, `forbidden`, `invalid`.

### `GET /v1/teams/{id}/members` (auth)

- 200: `{"members":[<member>, ...]}`, oldest member first.

### `PUT /v1/teams/{id}/members/{account_id}` (auth)

- Request: `{"role":"manager"}`.
- 200: the member.
- Errors: `not_found`, `forbidden`, `conflict` when this would leave the
  team without an owner, `invalid`.

### `DELETE /v1/teams/{id}/members/{account_id}` (auth)

This removes a member, or lets the caller leave. The member's shared bots
and skills become private, and its chats with the team's Team Bots are
archived.

- 204.
- Errors: `not_found`, `forbidden`, `conflict` for the team's last owner.

### `POST /v1/teams/join` (auth)

This puts the caller in the team an invite places into, and uses the
invite.

- Request: `{"code":"..."}`.
- 200: the caller's member answer.
- Errors: as `POST /v1/invites/accept`, `conflict` when the caller is in
  a team already, and `not_found` for an invite onto the server alone.

### `GET /v1/teams/{id}/audit?after=<seq>&limit=<n>` (auth)

The team's audit log: who created the team, who joined, left or changed
role, each policy and sign-in provider change, each bot shared or made
private, and each retention sweep.

- 200: `{"events":[{"seq":12,"kind":"team.member_added","time":"...","actor":"account/<id>","payload":{...}}, ...]}`,
  up to `limit` (1 to 200, default 50) events after `after` (default 0).
  The payloads are those of [Team events](#team-events).

### Team Bots

A member shares one of its own bots with its team; the bot is then a
**Team Bot**, and its answer carries `team_id`. Every member who opens it
gets a **chat** with it: a bot of its own, whose answer carries
`team_bot_id`. A chat runs on its own owner's computer with its owner's
vault, rules and approval cards; its transcript is private to its owner,
even from the Team Bot's owner. Its name, avatar, model and instructions are
the Team Bot's, and follow each change of them. A chat's memory is the Team
Bot's: what a chat's turns propose waits as `pending` for the Team Bot's
owner, whose own turns write memory at once; a chat's turns get
`remember` and not `update_memory` or `forget`. A chat's instructions and
memory are the Team Bot owner's text, not the chat owner's, so every turn of
a chat is tainted as outside content taints it, and what it proposes is
marked `untrusted`. Skills other members
published to the team are offered to every member's bots through
`list_team_skills` and `load_team_skill`; their text is another person's,
so reading it taints the turn as outside content does.

#### `POST /v1/bots/{id}/share` (auth)

- Request: `{"shared":true}` or `{"shared":false}`.
- 200: the bot. Making a Team Bot private archives every chat with it.
- Errors: `not_found`, `conflict` for a chat or an archived bot.

#### `GET /v1/team/bots` (auth)

- 200: `{"bots":[<bot>, ...]}`, the team's Team Bots, oldest first.

#### `POST /v1/team/bots/{id}/chat` (auth)

- 200: the caller's chat with the Team Bot, or the Team Bot itself for its
  owner. The first call creates the chat and answers 201. A chat archived
  when the Team Bot stopped being shared, or its owner left the team, comes
  back active with its history.
- Errors: `not_found`, which an archived Team Bot answers too, since it is
  shared with no team.

#### `GET /v1/team/skills` (auth)

- 200: `{"skills":[<skill>, ...]}`, the skills published to the caller's
  team, by owner, then by name. Files carry no `content`.

### Single sign-on

The instance admin can give a team an OpenID Connect provider. Its members
then sign in there: a sign-in finds the account linked to the provider's
subject; when none is, and the provider says the email is verified, in the
provider's domain and of no account on the server, it creates a `member`
account in the team and links it. Every other sign-in fails the same way.
An account found by its email alone is never signed in: a person with an
account links it to the provider once, while signed in. No account can
change its address to one in a provider's domain
([`PUT /v1/me/email`](#put-v1meemail-auth) answers `sso_domain`), so none
can hold a person's address before their first sign-in. An account that
held such an address before this rule, or before the provider was set,
keeps it. An account the sign-on created has a password no one knows, so it
cannot change its address: the address follows the provider. A later
sign-in whose token verifies another address, in the provider's domain and
of no account, moves the account to it and logs `account.email_changed`; any
other sign-in leaves the address and signs in as before. An account that
linked the provider from a session has a password of its own and changes its
address as any account does.

The client proves it started the flow with PKCE (RFC 7636 S256): it keeps a
random verifier and sends its challenge first.

#### `PUT /v1/teams/{id}/sso` (auth, admin only)

- Request: `{"issuer":"https://accounts.example.com","client_id":"...","client_secret":"...","email_domain":"example.com"}`.
  An empty `client_secret` keeps the one stored. The issuer must be an
  https URL without query or fragment that serves OpenID Connect
  Discovery, and the domain is unique on the server.
- 200: `{"team_id":"...","issuer":"...","client_id":"...","email_domain":"...","updated_at":"..."}`;
  the secret never comes back. The provider's redirect URI is
  `<public origin>/v1/sso/callback`.
- Errors: `forbidden`, `not_found`, `conflict` (domain taken), `invalid`.

#### `DELETE /v1/teams/{id}/sso` (auth, admin only)

- 204. Links stay, so the same people sign in again if a provider is set
  again.
- Errors: `forbidden`, `not_found` (no such team, or it has no provider).

#### `POST /v1/sso/start`

- Request: `{"email":"bo@example.com","client_challenge":"<43 characters>","return_to":"web"}`.
  `return_to` is `web` or `app`.
- 200: `{"url":"https://accounts.example.com/authorize?..."}`. Open it in
  the browser.
- Errors: `not_found` for a domain no team signs in with, `invalid`,
  `rate_limited` after five starts for one email, or 60 from one client
  address, within 15 minutes, `unavailable` when the server has no public
  origin or the provider cannot be reached. The client address is the one the
  connection came from, an IPv6 one counted by its /64; behind a reverse proxy
  that `listen.trusted_proxies` lists, it is the address `X-Forwarded-For`
  names. A refusal by address comes before the email is counted.

#### `POST /v1/sso/link` (auth)

As `POST /v1/sso/start` without `email`: links the caller to its identity
at its team's provider. A sign-in through the link then finds the caller.
The link completes only when the provider says the caller's own email,
verified; any other answer fails as `unauthenticated`, so a person who
finishes a sign-in that someone else started cannot be linked to that
someone's account.

#### `GET /v1/sso/callback?state=<state>&code=<code>`

The provider sends the browser here. The server answers 303 to the flow's
return: `<public origin>/#sso_code=<code>&sso_challenge=<challenge>` for
`web`, or `dalbang://sso#code=<code>&sso_challenge=<challenge>` for `app`,
where `<challenge>` is the `client_challenge` that started the flow. Every
tab of the web client sees a return, so a client takes up only a return
that names its own challenge. A failed sign-in answers 303 to the same
place with the error code in place of the grant code,
`<public origin>/#sso_error=<code>&sso_challenge=<challenge>` or
`dalbang://sso#sso_error=<code>&sso_challenge=<challenge>`, and an unknown
or used `state`, which names no flow, to the web client's with no
`sso_challenge`: `unauthenticated` for an
unknown state, an `error` parameter from the provider or a sign-in the rules
above refuse, `expired` for a flow older than 10 minutes, and `unavailable`
when the provider could not be reached. A server without a public origin
has no single sign-on and answers 503 `unavailable` with no redirect. The
grant code lasts two minutes and works once. Every answer carries `Cache-Control: no-store` and
`Referrer-Policy: no-referrer`.

#### `POST /v1/sso/exchange`

- Request: `{"code":"...","verifier":"..."}`.
- 201: a session. A wrong verifier uses the code up.
- Errors: `unauthenticated` for an unknown, used or lapsed code or a wrong
  verifier.

### Team events

Every change of this section is logged on the team's stream, which
`GET /v1/teams/{id}/audit` reads and the operator's OpenTelemetry export
sends (see [Telemetry export](#telemetry-export)). Payloads by kind:

| Kind | Payload |
|---|---|
| `team.created` | `{"team_id","name","owner"}` |
| `team.member_added` | `{"account_id","role","invite_id"}`; `invite_id` is absent for an account single sign-on created and for the owner a new team starts with |
| `team.member_role_changed` | `{"account_id","from","to"}` |
| `team.member_removed` | `{"account_id","role"}` |
| `team.policy_changed` | `{"name","policy"}`, the whole new policy |
| `team.sso_changed` | `{"issuer","client_id","email_domain"}`, all absent when the provider was removed |
| `bot.sharing_changed` | `{"bot_id","shared"}` |
| `retention.swept` | `{"messages","events","computers"}`: counts, and the accounts whose computers were destroyed. The computers' pass logs one for each computer it destroys, with `computers` naming that member and both counts 0 |

### Telemetry export

A server whose operator sets `telemetry.endpoint` sends its audit events,
and the Action Recording of every team that turns it on, to that
OpenTelemetry collector as OTLP/HTTP logs in protobuf. The audit events are
`setup.claimed`, `account.created`, `account.email_changed`,
`account.email_confirmed`, `session.started`, `session.revoked`,
`invite.created`, `invite.accepted` and the team events above; Action Recording adds `tool.called`, `tool.finished`,
`approval.decided` and `review.denied` of the team's members' bots.
Each event goes with the team it concerned, and under the Action
Recording that team had, when it happened, however late the export sends
it: a call made while recording was off is never sent, and one made while
it was on is sent with its team after its member left.

Each event is one log record of the resource `service.name` `dalbang`:
its time, severity INFO, the kind as body and `event_name`, and the
attributes `dalbang.event.seq` (an integer), `dalbang.event.stream`,
`dalbang.event.actor`, `dalbang.team.id` when the event concerns a team,
and `dalbang.<field>` for each payload field that holds an ID, a state, a
kind, a role, a count or a time. No record holds free text: no name, email,
message, policy rule, or Auto Review's action, target or reason.

The export is at least once: a batch the collector has not acknowledged
is sent again, so a collector drops a record whose `dalbang.event.seq` it
has seen. Only a 2xx answer that rejects no record acknowledges a batch: a
refusal, and a partial success that rejects records, hold the export,
which logs the failure and retries, waiting up to a minute, until the
operator fixes the collector.

## MCP servers

An account connects MCP servers, and its bots call their tools. Every call
goes through approvals, as any tool call does, and every call is
`external` whatever the tool says of itself: a call to a server reached
over HTTP sends its arguments off the server, and a stdio server's command
is code on the account's computer, which reaches the network as a shell
command does and runs afresh, from files the bot can write, on each call.
What a server
answers is outside content: a turn that reads it is tainted. So is what a
server says of its tools, which the bot reads with them: every turn of a
task offered an MCP server's tools is tainted, so each of its calls that
can reach the network asks a person first.

Each call is a connection of its own, so a server keeps nothing between
calls. A stdio server's command starts in the account's computer for each
one, as the desktop user in its home, and is stopped five seconds after
its input ends. The server reaches MCP servers and their authorization
servers only at public addresses; a server on a private network can run
through stdio on the computer instead. A result's text reaches the bot as
it came, structured content as JSON, and an image, audio or binary
resource as a line that names its kind and size.

A **server** answer:

```json
{
  "id": "...",
  "name": "github",
  "transport": {"kind": "streamable_http", "url": "https://mcp.example.com/mcp"},
  "auth": {"kind": "oauth", "scopes": ["repo"]},
  "enabled": true,
  "state": "needs_sign_in",
  "problem": "...",
  "tools": [{"name": "search_issues", "description": "...", "effect": "external"}],
  "created_at": "2026-12-09T09:30:00Z",
  "updated_at": "2026-12-09T09:30:00Z"
}
```

- `transport.kind` is `streamable_http` or `sse`, with `url`, or
  `stdio`, with `command`: the program and its arguments, run on the
  account's computer without a shell.
- `auth.kind` is `none`, `bearer`, with `token_item`, or `oauth`, with
  optional `scopes`. A stdio server takes `none`.
- `state` is `ready`, `needs_sign_in` (an OAuth server has no working
  tokens: sign in again) or `failed`, with `problem` saying how the last
  connection failed. Only an enabled, `ready` server's tools are offered to
  bots.
- `tools` are what the last connection listed, with the account's vault
  values and sign-in secrets masked in each description and input schema;
  a tool whose name holds one is left out. A bot calls one as
  `mcp_<server name>_<tool name>`; a tool whose name does not fit 64 bytes
  of letters, digits, `_` and `-` that way is not offered, nor is one
  whose input schema is not a JSON object schema.

**Server input** is the request body of create and update:
`{"name":"github","transport":{...},"auth":{...},"enabled":true}`.

- `name` is 1 to 16 lowercase letters and digits, unique per account.
- `url` is an `https` URL without user name, password or fragment.
- `command` has 1 to 64 entries, each one line of text.
- `token_item` is the ID of a `secure_value` vault item of the caller's
  whose `origins` list the server URL's origin. The server sends its value
  as `Authorization: Bearer` to that origin alone; choosing the item is the
  owner's allow of that use, and the value reaches no model. The value is at
  least 8 bytes, since a shorter one is too short to keep out of the bot's
  view should the server echo it: `auth.token_item` refuses an item with a
  shorter value, and a connection whose item was shortened since fails.
- `scopes` holds up to 32 OAuth scope tokens.

Every input error is `invalid`, and its `field` is `name`,
`transport.kind`, `transport.url`, `transport.command`, `auth.kind`,
`auth.token_item` or `auth.scopes`.

A **connection** answer is `{"server": <server>, "sign_in_url": "..."}`.
`sign_in_url` is present when the server needs a person to sign in: open
it in a browser window beside the client, which stays open. Its `state`
parameter names the sign-in, so a client recognizes the return of a sign-in
it started. The authorization server sends the browser back to the redirect
URI, [`GET /v1/mcp/oauth/callback`](#get-v1mcpoauthcallback-no-auth) on this
server's public origin, and the signed-in client that started the sign-in
finishes it; see [How a sign-in returns](#how-a-sign-in-returns). OAuth uses
PKCE with S256 and resource indicators, and the server
registers itself as a client by dynamic client registration when it has no
client yet at the server's authorization server. Tokens and the client
secret are sealed to the account's vault key and never leave the server,
but for the token endpoint and the MCP server they sign in to. Each is at
least 8 bytes: a registration that gives a shorter client secret leaves the
server `failed`, a sign-in given a shorter token fails with `forbidden`, and
a refresh that does fails the connection. An access
token the server refuses is refreshed once; a refresh token the
authorization server refuses drops the sign-in, and the server comes back
`needs_sign_in`.

A server started without its vault identity answers every MCP server route
with `unavailable`.

### `GET /v1/mcp-servers` (auth)

- 200: `{"servers":[<server>, ...]}`, by name.

### `POST /v1/mcp-servers` (auth)

This adds a server and connects it.

- Request: server input, and the query parameter `return_to` of
  [How a sign-in returns](#how-a-sign-in-returns).
- 201: the connection answer. A connection that fails is no error: the
  server comes back `failed`, and so does a stdio server whose computer
  is not `ready`.
- Errors: `conflict` (the name is taken), `invalid`.

### `PUT /v1/mcp-servers/{id}` (auth)

This replaces the settings and connects the server again. A change of
transport or auth drops its OAuth tokens.

- Request: server input, and the query parameter `return_to` of
  [How a sign-in returns](#how-a-sign-in-returns).
- 200: the connection answer, as for create.
- Errors: `not_found`, `conflict` (the name is taken), `invalid`.

### `DELETE /v1/mcp-servers/{id}` (auth)

- 204, with no body.
- Errors: `not_found`.

### `POST /v1/mcp-servers/{id}/connect` (auth)

This connects the server again and lists its tools, and starts a sign-in
when an OAuth server has no working tokens.

- Request: no body, and the query parameter `return_to` of
  [How a sign-in returns](#how-a-sign-in-returns).
- 200: the connection answer.
- Errors: `not_found`, `conflict` (a stdio server on a computer that is not
  `ready`).

### How a sign-in returns

A request that starts a sign-in, create, update or connect, says how the
redirect hands its result back by the query parameter `return_to`: `web`,
the default, for a client in a browser, or `app` for the native app. Any
other value, or a second `return_to`, is `invalid` with `field`
`return_to`.

1. The client opens `sign_in_url` and keeps its `state` parameter as a
   sign-in it started.
2. The person signs in at the authorization server, which sends the browser
   to the redirect URI with `state` and `code`. That browser holds no
   session. The landing route takes the sign-in, parks the code on the
   server, and answers with a page that holds the *handoff*: the state and a
   one-time secret that no header, log, event or other answer carries.
3. The page hands the handoff to a client of the same device. For `web` it
   posts the text `{"state":"...","handoff":"..."}` on the BroadcastChannel
   `dalbang-mcp-sign-in`, which every page of the server's origin shares. For
   `app` it links the native app at
   `dalbang://mcp-sign-in#state=<state>&handoff=<secret>` and runs no script.
4. The client that started the sign-in takes the return up, and only when
   its state is one that client started: every tab of the origin sees every
   return, and a tab that did not start the sign-in ignores it. The client
   posts the handoff to
   [`POST /v1/mcp/oauth/finish`](#post-v1mcpoauthfinish-auth) with its
   session.

The native app starts each sign-in with `return_to=app` and keeps its state
for 10 minutes on the device, through a restart of the app. It reads a
`dalbang://mcp-sign-in` link only when its fragment holds a `state` and a
`handoff`, each once and not empty, and nothing else, whether the link opened
the app or came while it ran, and it never logs one. It takes a return up
only once its stored session has loaded, and only for a state it kept; a
sign-out forgets them all.

The state alone finishes nothing, since whoever started a sign-in knows it:
the server finishes a sign-in only with the secret, for the account that
started it. The address of the redirect lands at most once, so a second load
of it gets no handoff, and any finish of a landing takes it.

### `GET /v1/mcp/oauth/callback` (no auth)

This is the redirect URI of every OAuth MCP server, on this server's public
origin. The authorization server sends the browser here, and the browser has
no session. Only GET lands a sign-in: HEAD and every other method answer
`invalid` and land nothing.

- Query: `state` and `code`, each given once, the code at most 4 KiB.
  `error` is the authorization server's refusal.
- 200: an HTML page that hands the handoff over as the sign-in's `return_to`
  says. The `web` page's one script posts it, and the policy admits that
  script by its nonce and nothing else.
- Errors, as the HTML page that says the sign-in failed and holds no
  handoff: 400 (`error`, a missing or repeated parameter, or a code that is
  empty or too long), 404 (an unknown state, or one that already landed,
  which is every load of an address after the first), 410 (more than 10
  minutes after the sign-in started) and 503 (the server serves no MCP).
- Every page it answers with is `Cache-Control: no-store` and
  `Referrer-Policy: no-referrer`, and no header carries the handoff.

### `POST /v1/mcp/oauth/finish` (auth)

This finishes a landed sign-in with its handoff. Only a session of the
account that started the sign-in does, and only with the secret the landing
page gave the browser. Any finish of a landing takes it, whether it succeeds
or not, so a try with another account's session or another secret spends the
sign-in without exchanging its code.

- Request: `{"state":"...","handoff":"..."}`.
- 200: `{"server": <server>}`, connected again with its tools listed.
- Errors: `not_found` (a state that has not landed or was taken, a sign-in
  of another account's, or a missing or wrong `handoff`), `expired` (a
  landed sign-in finished more than 10 minutes after it started),
  `forbidden` (the authorization server refused the code, or issued a token
  shorter than 8 bytes).

### MCP questions

During a tool call, an MCP server may ask the bot's owner a question, and
the call waits for the answer, with the task `waiting`. The model sees
neither the question nor the answer; the answer goes to the server alone.

1. The bot's stream carries `mcp.elicitation_requested`:
   `{"elicitation_id","task_id","server","mode","message","fields"?,"url"?,"expires_at"}`.
   `message` is the server's, outside content to show as such, with the
   account's vault values and sign-in secrets masked. A question whose
   `fields` or `url` holds one of them is declined without being asked.
   - `mode` `form`: `fields` is the JSON schema of the answer, an object
     of fields of the types `string` (plain, or of format `email`, `uri`,
     `date` or `date-time`, or one of an `enum`), `number`, `integer`,
     `boolean` and `array`. A form is for what is not secret; the client
     shows it, and the person submits or declines it.
   - `mode` `url`: `url` is an `https` page of the server's, for what
     is secret. The client opens it in the person's browser, never inside
     the app, and the person says when they are done or declines. A
     question whose page is not `https` is declined without being asked.
2. The client answers with `POST /v1/mcp-elicitations/{id}/answer`.
3. The stream carries `mcp.elicitation_closed`:
   `{"elicitation_id","task_id","outcome"}`, `outcome` `accepted`,
   `declined`, `cancelled`, `expired` (unanswered when its call's five
   minutes ran out, at `expires_at`) or `stopped` (the task stopped). It
   never carries the answer. A question whose server stopped first, as at a
   restart, closes with the next `tool.finished` of its task instead.

### `POST /v1/mcp-elicitations/{id}/answer` (auth)

- Request: `{"action":"accept","content":{...}}`. `action` is
  `accept`, `decline` or `cancel`; `content`, an object of the form's
  fields with every required one, comes only with a form's `accept`.
- 204, with no body. The first answer counts.
- Errors: `not_found` (unknown, not the caller's, answered or closed),
  `invalid` with field `action` or `content`.

## Pages

A bot publishes pages: a title and a Markdown or HTML body, served at
`/p/<id>`. A page's text is the bot's, and may come from outside content,
so a bot that reads a page back reads it as outside content.

A page's `access` says who reads it:

- `private`: its bot's owner, signed in.
- `account`: any account of this server, signed in.
- `link`: anyone who has the address. The ID is 26 random base32 letters,
  130 bits, so the address cannot be guessed.

Publishing or changing a page is an `external` effect at every access: a
page loads images from the web when it is opened, and their addresses
can carry what the bot wrote. So a bot asks before it publishes
any page when its turn read outside content.

A **page** answer:

```json
{
  "id": "...",
  "bot_id": "...",
  "title": "Weekly report",
  "format": "markdown",
  "access": "link",
  "url": "/p/<id>",
  "created_at": "2026-12-09T09:30:00Z",
  "updated_at": "2026-12-09T09:30:00Z"
}
```

- `format` is `markdown` or `html`.

### `GET /v1/pages` (auth)

- 200: `{"pages":[<page>, ...]}`, the pages of the caller's bots, oldest
  first. Bodies are read at `/p/<id>`.

### `DELETE /v1/pages/{id}` (auth)

- 204, with no body.
- Errors: `not_found`.

### `GET /p/{id}`

This serves a page as an HTML document. It is outside `/v1`, so the
`Dalbang-Api` header does not apply. A request may carry
`Authorization: Bearer <access token>`; a browser navigation carries none,
so a client shows a `private` or `account` page by fetching it with the
header and showing the document in a sandboxed frame.

- 200: the page. A `markdown` page is rendered to HTML with any raw HTML in
  it escaped; an `html` page is served as written. Headers:
  - `Content-Type: text/html; charset=utf-8`
  - `Content-Security-Policy: sandbox; default-src 'none'; img-src data:
    https:; style-src 'unsafe-inline'` (one line). `sandbox` with no
    flags runs no script, and without `allow-same-origin` gives the
    document an opaque origin, so a page never acts in the app's origin: it
    cannot read the app's storage, cookies or tokens, or call the API as
    the viewer. `default-src 'none'` keeps it from loading anything but
    images and inline styles.
  - `X-Content-Type-Options: nosniff`
  - `Referrer-Policy: no-referrer`
  - `Cache-Control: no-store`
  - `Cross-Origin-Resource-Policy: same-origin`
- 404 `not_found`, with the JSON error body, for an unknown ID, an ID of
  another shape, and a page the request may not read: without a session,
  any but a `link` page; another account's `private` page. The answers are
  the same, so they tell nothing of a page the requester may not read.
- 410 `expired` for an expired access token, whatever the page: refresh
  and retry. An unknown or revoked token counts as none.

## Attention

An **attention** is one thing a person is asked to notice about a bot, as
the [state table](state-table.md) lists them in its Notification column. The
server raises it and escalates it rung by rung until a device acknowledges
it or what it was about ends.

| `kind` | State-table row | `subject_id` | Ladder |
|---|---|---|---|
| `approval` | 5 | the approval card | notified, pushed, emailed |
| `secure_form` | 8 | the Secure Form | notified, pushed, emailed |
| `mcp_question` | 27 | the MCP question | notified, pushed, emailed |
| `memory_entry` | 25 | the memory entry | notified, pushed, emailed |
| `task_failed` | 11, 13 to 16 | the task | notified, pushed |
| `routine_paused` | 22 | the routine | notified, pushed |
| `routine_failed` | 23 | the routine run | notified, pushed |
| `message` | 20 | the task the message answers | notified, pushed |

A failed computer (row 17) belongs to the account, not to a bot, so only
the clients that are connected notify of it. So do a channel that stopped
(row 44), a task that a channel's message started (row 46) and a removal from
the team (row 29): the server raises no attention for them, and their words go
on by neither Web Push nor email. A memory entry waits (row 25) when a member's
chat with a Team Bot proposes it, so its attention is the Team Bot's and its
owner's, not the chat's.

**The rungs.**

- **notified**: at the raise, `attention.raised` reaches every connected
  client. A client notifies from the row's own signal, as the
  [state table](state-table.md) says, keyed by `subject_id`;
  `attention.raised` tells it which attention that notification is, so it
  can acknowledge it and dismiss it on `attention.ended`.
- **pushed**: 1 minute after the raise, a Web Push to every subscription of
  the account whose session is still live (see [Web Push](#web-push)). A
  subscription of a revoked or lapsed session is deleted and gets nothing.
- **emailed**: 10 minutes after the raise, an email to the account's own
  address, for the kinds that wait on a person, when that address is
  confirmed. A card a background task raised
  lapses after 30 minutes, so the email leaves 20 to act. The email opens
  with the server's link to the bot's chat; the body, whose words a bot or
  an MCP server may have chosen, follows as one quoted line.

An attention whose subject lapses by itself takes its rungs within the time
it has. The push is due after its delay or after a third of that time,
whichever is sooner, and the email after its delay or after two thirds of
that time, so the last third is left to act on the email. An [MCP
question](#mcp-questions) lapses with its call's five minutes, at the
`expires_at` of its `mcp.elicitation_requested`: one asked as its call begins
is pushed after 1 minute and emailed after 3 minutes 20 seconds, and one
asked three minutes into its call, with 2 minutes left, is pushed after 40
seconds and emailed after 80 seconds.

**Whose address.** The server mails only a confirmed address (see
[Email confirmation](#email-confirmation)): the first admin's, which the
operator gave with the setup token, the address of an invite that names one,
which whoever accepts must type, in any letter case, and any address whose
holder opened the link the server mailed to it. The holder of an invite that
names none chooses an address that nothing confirms, which could be anyone's,
so the server mails it only that link: for that account the ladder ends at
`pushed`, the server never takes its `emailed` rung and logs none, and
`GET /v1/server/status` answers it `"email":"unconfirmed"`. The ladder is
settled when the push goes out, and the address is checked again when the
email would, so a card that waits when its holder confirms keeps the ladder
it has, and one that waits when the address changes takes its rung and is
mailed nothing. An account that a server made before it kept this mark is
mailed only if the event log shows that the operator or an invite named its
address.

Each rung is taken once, logged as `attention.escalated` before the push or
email goes out: a server that stops between the two loses that one send
rather than repeating it. A rung due while the server was down is sent when
it starts, after the tasks the stop cut short have settled their cards,
forms and questions. Each account's rungs go out in order, apart from every
other account's, so a push service or mailbox that is slow to answer delays
only the rungs of the account that named it. A server that stops drops the
rungs it took and has not sent. A server without Web Push or email skips that rung and goes on to
the next. The title and body of every rung are the state table's
Notification words, scrubbed of the owner's vault values. When the server's
vault identity cannot open the owner's vault, so nothing can be scrubbed,
they are only the server's own words for the kind, such as "A bot needs
your approval", with no body.

**The end.** The first of these ends an attention, and later ones change
nothing:

- **acknowledged**: a device called
  [`POST /v1/attentions/{id}/acknowledge`](#post-v1attentionsidacknowledge-auth).
- **resolved**: what it was about ended: a card was decided or lapsed, a
  form or question closed, as one a restart cut short does when its task
  resumes, a memory entry was decided or deleted, a routine's pause ended or the
  routine was deleted, or a newer message of the bot replaced an unread
  one.

Either way the server logs `attention.ended`, and every device dismisses
the notification it showed. An acknowledgement decides nothing: a card still
waits for Allow or Deny, and Allow takes a tap on the card in the app.

**When a client acknowledges.** A client acknowledges an attention when the
person sees its subject: when the bot's chat that shows it is in front of an
app in the foreground, or when the person taps its notification, or acts on
it. Receiving or showing a notification is not an acknowledgement.

### `POST /v1/attentions/{id}/acknowledge` (auth)

- 204, with no body, also for an attention that ended already.
- Errors: `not_found` for an attention that is unknown or not of the
  caller's bots.

## Channels

A channel connects one bot to a service: Slack, Microsoft Teams, a mailbox
of the bot's own, or the person's X account. A message that reaches a
channel starts a background task of the bot, one task for each message,
and the bot answers it on the channel it came from. A bot has at most one
channel of each kind; an account has one X channel, whose bot is its main
bot, the one its X posts reach.

Everything a message carries is outside content. The task reads the sender
and the text as an untrusted tool result, never as its owner's words, so
the task is tainted from its first turn: every call in it that can reach
the network, write to the bot's memory or speak for the person asks first.
A message that arrives while the bot works waits, and starts its own task
when the bot is free, oldest first. A channel keeps at most 50 waiting
messages. A message past that is refused: Slack delivers it again, since
it stays unacknowledged; Teams gets `rate_limited`; a mailbox reads it
again on its next check. An X mention past that is dropped, since the
mentions are read for the whole deployment at once and one account's full
queue must not hold everyone else's posts.

A reply is a draft. The bot writes it with `reply_message`, or on X with
`confirm_post`, and both are `gated`: each raises a card whose action
names the service and whose target holds the recipient and the whole text,
and the reply leaves only on the person's allow, from the card. No rule
and no review lets a reply leave without one. A reply to mail goes to the
first address its `Reply-To` names, or to its sender when it names none,
and the card shows that address. On X a reply only ever says
"Got it. Your bot is on it; its answers wait in dalbang.": every X reply is
public, so the bot's answers stay in its chat.

Tokens, secrets and passwords live in the account's vault, as items the
channel names, and reach no model; the vault scrubber masks every value
of them in what tasks read. A message whose ID or reply address holds one
is refused and kept nowhere, since a masked ID would name another message.
An X link keeps no token of the person's: it keeps their X user ID and
username alone. A team's `retention.messages_days` deletes a channel's
messages with its bot's transcript.

A **channel** answer:

```json
{
  "id": "...",
  "bot_id": "...",
  "spec": {"kind": "slack", "app_token_item": "...", "bot_token_item": "..."},
  "enabled": true,
  "state": "failed",
  "problem": "credentials",
  "created_at": "2026-12-10T09:30:00Z",
  "updated_at": "2026-12-10T09:30:00Z"
}
```

- `spec.kind` names the service, and the rest of `spec` is the kind's
  settings:
  - `slack`: `app_token_item`, the app-level token that opens Socket Mode
    connections, and `bot_token_item`, the bot token that posts. Each is
    the ID of a `secure_value` vault item whose `origins` list
    `https://slack.com`, and they are two different items. The channel
    takes direct messages to the app's bot user and messages that mention
    it.
  - `teams`: `app_id` and `tenant_id`, the lowercase GUIDs of a
    single-tenant Bot Framework registration, and `client_secret_item`, a
    `secure_value` item whose `origins` list
    `https://login.microsoftonline.com`. The registration's messaging
    endpoint is `https://<server>/v1/channels/{id}/teams/activities`.
  - `mailbox`: `login_item`, a `login` item whose `origins` list
    `https://<imap_host>` and `https://<smtp_host>`; `address`, the
    mailbox's own address, in lowercase; `imap_host` and `imap_port`
    (993) and `smtp_host` and `smtp_port` (465), both spoken over
    implicit TLS with a verified certificate, at public addresses only; and
    `folder`, read for new mail. Mail in the folder when the channel
    starts starts nothing.
  - `x`: `user_id` and `username` of the linked X account. Only a link
    makes one: see [X links](#x-links).
- `state` is `ready` or `failed`, with `problem`: `credentials` (the
  service refused the tokens, secret or sign-in), `vault_item` (an item
  the channel names is gone, no longer of the kind or origins it needs, or
  holds a value shorter than 8 bytes, too short to keep out of the bot's
  view) or `unreachable` (the service could not be reached, or broke its
  protocol). A Slack channel is `ready` while its Socket Mode connection
  is open, and `failed` while none can open. A mailbox channel is `ready`
  while each read of its folder and the sign-in to its SMTP server that
  follows succeed, so a read does not clear a refused SMTP login; a
  refused IMAP login stops the reads until an update or a Test, and a
  refused SMTP login stops none, since reading needs no outgoing server. Create and update store the
  channel before they check it, and the listener follows what is stored,
  even when the check is cut short; changing or deleting a vault item
  restarts the listeners of the channels that sign in with it. The server
  never quotes the service's own words.
- A disabled channel receives nothing. Its waiting messages are still
  answered. An X channel is always enabled; deleting it unlinks the X
  account.

**Channel input** is the request body of create and update:
`{"spec":{...},"enabled":true}`. Every input error is `invalid`, and its
`field` is `spec.kind`, or the `spec.` field named above, such as
`spec.app_id`. An item that is not the caller's, or not of the kind and
origins the field needs, is `invalid` for its field. A client cannot
create an X channel or change its spec: `spec.kind` `x` is `invalid`.

A server started without its vault identity answers every channel route
with `unavailable`.

### `GET /v1/channels` (auth)

- 200: `{"channels":[<channel>, ...]}`, by bot, then kind.

### `POST /v1/bots/{id}/channels` (auth)

This adds a channel to the bot and checks it, as Test does.

- Request: channel input.
- 201: the channel. A check that fails is no error: the channel comes back
  `failed`.
- Errors: `not_found`, `conflict` (the bot has a channel of the kind, is
  archived, or is a chat with a Team Bot, which holds none), `invalid`.

### `PUT /v1/channels/{id}` (auth)

This replaces the spec and `enabled` and checks the channel again. An X
channel changes only by linking again, so every update of one is
`invalid` for `spec.kind`.

- Request: channel input, of the channel's own kind.
- 200: the channel.
- Errors: `not_found`, `conflict` (the bot is archived), `invalid`.

### `DELETE /v1/channels/{id}` (auth)

This deletes the channel with its waiting messages. A task that answers a
message of the channel goes on, and its reply fails.

- 204, with no body.
- Errors: `not_found`, `conflict` (the bot is archived).

### `POST /v1/channels/{id}/test` (auth)

The settings screen's Test button. This opens the channel's vault items
and signs in to its service with them: Slack with both tokens, Teams by
trading the secret for a token, a mailbox to IMAP and to SMTP, sending
nothing, and X by reading the deployment's mentions. A change of state logs
`channel.state_changed`. The channel's listener starts again when it had
stopped or the channel was `failed`; a working Slack connection stays
open.

- 200: the channel, `ready` or `failed` with its `problem`.
- Errors: `not_found`.

### `POST /v1/channels/{id}/teams/activities`

Bot Framework posts activities here. It needs no session: the request's
`Authorization: Bearer` token must be signed by a key that Bot Framework's
OpenID metadata lists, with Bot Framework's issuer, the channel's `app_id`
as audience, a lifetime that holds now, and a `serviceurl` claim equal to
the activity's `serviceUrl`, which the reply then goes to. The key that
signed it must endorse the activity's `channelId`.

- 200, with no body: the activity was stored, or carried no message, or
  was stored before.
- 401 `unauthenticated`: an unknown, disabled or non-Teams channel, or a
  token that fails any check, alike.
- 429 `rate_limited`: the channel keeps 50 waiting messages.
- 400 `invalid`: a body that is not an activity.
- 503 `unavailable`: Bot Framework's keys could not be fetched and the
  server keeps none from an earlier fetch, or the server connects no Teams
  channels.

### X links

The deployment's operator configures one X account and one X app; a post
that mentions that account reaches the main bot of the person who wrote it,
once they link their X account. The server reads the mentions every
minute or more, after the newest it read; posts of authors who linked no
account start nothing. When the server first reads the mentions, those
already there start nothing.

The link uses OAuth 2.0 with PKCE (S256) against X. The verifier is sealed
to the account's vault key, the state is kept as its hash, lands one link
and lapses after 10 minutes, and the token X gives is used once to read who
signed in, then revoked. An account has one link under way: a new one
replaces the account's unfinished one, landed or not, whose state and
handoff then complete nothing.

A link returns as an MCP sign-in does, in two steps, so that only a client
of the account that started it finishes it:

1. The client opens `sign_in_url` and keeps its `state` parameter as a
   link it started.
2. The person signs in at X, which sends the browser to the callback with
   `state` and `code`. That browser holds no session. The callback takes
   the link, trades the code at once, since X's code lapses within
   seconds, parks the X account it names on the server, and answers with a
   page that holds the *handoff*: the state and a one-time secret that no
   header, log, event or other answer carries.
3. The page hands the handoff to a client of the same device. For `web` it
   posts the text `{"state":"...","handoff":"..."}` on the BroadcastChannel
   `dalbang-x-link`, which every page of the server's origin shares. For
   `app` it links the native app at
   `dalbang://x-link#state=<state>&handoff=<secret>` and runs no script.
4. The client that started the link takes the return up, and only when its
   state is one that client started, and posts the handoff to
   [`POST /v1/x/oauth/finish`](#post-v1xoauthfinish-auth) with its session.

The state alone links nothing, since whoever started a link knows it: the
server makes the channel only with the secret, for the account that started
the link. The callback's address lands at most once, so a second load of it
gets no handoff, and any finish of a landing takes it.

On a server whose operator configured no X account, every route of a link
answers `unavailable`.

### `POST /v1/bots/{id}/x-link` (auth)

This starts a link of the caller's X account to the bot, their main bot.
The query parameter `return_to`, `web` by default or `app`, says how
the callback hands the link back, as an MCP sign-in's does; any other
value, or a second `return_to`, is `invalid` with `field` `return_to`.

- 200: `{"sign_in_url":"..."}`: open it in a browser.
- Errors: `not_found`, `conflict` (the bot is archived, or is a chat with a
  Team Bot, which holds no channel), `invalid`.

### `GET /v1/x/oauth/callback` (no auth)

X sends the person's browser here after the sign-in. It needs no session,
and it links nothing. Only GET lands a link: HEAD and every other method
answer `invalid` and land nothing.

- Query: `state` and `code`, each given once, the code at most 4 KiB.
  `error` is X's refusal.
- 200: an HTML page that hands the handoff over as the link's `return_to`
  says, under the policy of the MCP callback's page.
- Errors, as an HTML page that says the link failed and holds no handoff:
  400 (`error`, or a missing, repeated, empty or too long parameter), 404
  (an unknown state, or one that already landed), 410 (more than 10 minutes
  after the link started), 403 (X refused the code) and 503 (X could not be
  reached, or the server links no X accounts).
- Every page it answers with carries the headers of the MCP callback's.

### `POST /v1/x/oauth/finish` (auth)

This finishes a landed link with its handoff. Only a session of the account
that started the link does, and only with the secret the callback's page
gave the browser. Any finish of a landing takes it, whether it succeeds or
not, so a try with another account's session or another secret spends the
link.

- Request: `{"state":"...","handoff":"..."}`.
- 200: the X channel, on the bot the link named, in place of the account's
  earlier one.
- Errors: `not_found` (a state that has not landed or was taken, a link of
  another account's, a missing or wrong `handoff`, or a bot that is gone),
  `expired` (a landed link finished more than 10 minutes after it started),
  `conflict` (the bot is archived, or another account linked the X
  account).

### Meetings

A bot joins a web meeting in the computer's browser with
`join_meeting`, given a meeting's `https` URL at `meet.google.com`,
`teams.microsoft.com`, `teams.live.com`, or `zoom.us` and the names
under it. Joining is `gated`: the others in the meeting see the bot join,
so it asks first. The bot joins with camera and microphone off and turns
the platform's captions on, then reads them with `read_captions`, a
`read` tool whose lines are outside content, so they taint the turn. A
line shows its speaker cut to 256 bytes and its text to 4096, after the
account's vault values in them are masked. `leave_meeting` leaves and closes
the tab. Only a join wakes the computer
and opens its browser; `read_captions` and `leave_meeting` find no
meeting where no browser runs. One join runs at a time on a computer, and
a join cut short, as when its task stops, closes the tab it opened.
Meetings run captions-only: the computer has no WebRTC, so the bot neither
hears nor speaks.

## Web Push

The web app subscribes through its service worker; the desktop apps notify
through the system and need no subscription. Each subscription belongs to
the session that made it: signing out, or a session revoked or lapsed, stops
its pushes.

Each push is encrypted with `aes128gcm` to the subscription's keys (RFC
8291), signed with the server's VAPID key (RFC 8292), sent with `Urgency:
high` for the kinds that wait on a person and `normal` for the others,
and kept by the push service for at most 30 minutes. Its plaintext is one
JSON object, at most 3993 bytes:

```json
{"attention_id": "...", "bot_id": "...", "kind": "approval", "subject_id": "...",
 "title": "Scout needs your approval: Send an email", "body": "To ada@example.com"}
```

The service worker shows `title` and `body` and tags the notification
as the app tags its own notice of the same subject, such as `card:<subject_id>`
for an approval or `unread:<bot_id>` for a message, so a push replaces a
notification the open page showed rather than adding a second; an open page
closes it by that tag on `attention.ended`. A tap opens `/?bot=<bot_id>`; the service worker holds
no token, so the page it opens acknowledges, by the rule above, once the
chat is in front. A notification offers no action that decides anything.

Web Push reaches browsers only. A desktop or mobile app that is not running
gets no push rung: on a phone, the email rung is what reaches it while the
native push decision is open, when the account's address is confirmed (see
[Attention](#attention); an account whose holder chose its address confirms it
with [a link](#email-confirmation)). Otherwise the account is told only while
an app runs, or in a browser that subscribed.

The server sends pushes only to push services whose every address is
public. One that answers 404 or 410 has forgotten the subscription, which
the server then deletes.

### `POST /v1/push-subscriptions` (auth)

- Request: `{"endpoint":"https://...","keys":{"p256dh":"...","auth":"..."}}`,
  the fields of the browser's `PushSubscription.toJSON()` without its
  `expirationTime`, which the client leaves out. `endpoint` is
  an https URL of at most 2048 bytes; `p256dh` is an uncompressed P-256
  point and `auth` 16 bytes, each unpadded base64url.
- 201: `{"id":"...","created_at":"..."}`. A subscription with the same
  `endpoint` is replaced, whoever's it was.
- Errors: `invalid` (field `endpoint`, `keys.p256dh` or `keys.auth`),
  `conflict` when the account has 20 subscriptions, `unavailable` when
  `push` is `unavailable`.

### `DELETE /v1/push-subscriptions/{id}` (auth)

- 204, with no body.
- Errors: `not_found` for a subscription that is unknown or not the
  caller's account's.

## Links

| Link | Opens |
|---|---|
| `<origin>/?bot=<bot_id>` | The web app on the bot's chat. Emails and Web Push notifications carry this link. |
| `dalbang://open?server=<origin>&bot=<bot_id>` | The desktop or mobile app on the bot's chat. `server` is the server's https origin, or an http loopback origin; `bot` is optional. |
| `dalbang://mcp-sign-in#state=<state>&handoff=<secret>` | The desktop or mobile app, to finish an MCP sign-in; see [How a sign-in returns](#how-a-sign-in-returns). |
| `org.gosuda.dalbang:/oauth/callback` | Reserved for [app sign-in](#app-sign-in). |

A link never changes the app's server address or signs in by itself. A
`dalbang://open` link that names a server other than the one the app uses
asks first: "Open <host>? This app is connected to <other host>.", with
Switch and Cancel; Switch shows that server's sign-in. A link with any other
path or parameter, or a `server` that is no origin, opens nothing.

## Voice

A person can talk with any bot. Voice needs a **speech endpoint**, which the
operator sets in the server's config: any API that serves OpenAI's audio
routes, or xAI's `/v1/stt` and `/v1/tts`, by its base URL, a local server
included. A **realtime model** (`grok-voice-3.0` or `gpt-realtime-2.1`) is
an opt-in on top of it. [`GET /v1/server/status`](#get-v1serverstatus-auth)
reports both. A server without a speech endpoint answers every voice route
with 503 `unavailable` and a message that names the fix; a realtime
conversation on a server without a realtime model is refused the same way.

**Audio.** Every recording, audio frame and spoken reply is 16-bit signed
little-endian PCM, one channel, 24000 samples a second: 48000 bytes a
second. Clients record and play it as it is.

**Vault values.** The words the server makes of speech, a dictation, a
voice memo, an utterance, a hand-off of the realtime model or a line of
its transcript, have the caller's vault values masked as `[secret]` before
they are returned, posted or logged, and a reply is spoken from text so
masked. Audio is not masked: what the person says reaches the speech
endpoint or the realtime model as they said it.

**Voice may deny or stop, never allow.** Saying to stop stops the bot's task
as [`POST /v1/tasks/{id}/stop`](#post-v1tasksidstop-auth) does. Saying to
deny denies the card the task waits on, logged as `approval.decided` with
`source` `person`. Nothing said allows a card: Allow takes a tap, through
[`POST /v1/approvals/{id}/decision`](#post-v1approvalsiddecision-auth).

### `POST /v1/speech/transcriptions` (auth)

Dictation: the words of a recording, for the person to edit before posting
them. The server logs and keeps nothing.

- Request: the recording, with `Content-Type: audio/pcm`. It holds whole
  samples and lasts at most 5 minutes, 14,400,000 bytes.
- 200: `{"text":"..."}`, empty when the recording holds no words.
- Errors: `invalid` (field `audio`, or `content_type` for another type),
  `unavailable`.

### `POST /v1/bots/{id}/voice-memos` (auth)

A voice memo: the words of a recording, posted to the bot as
[`POST /v1/bots/{id}/messages`](#post-v1botsidmessages-auth) posts text.
The audio is not kept.

- Request: the recording, as for dictation.
- 201: `{"task_id":"...","text":"..."}`: the task the words joined or
  started, and the words.
- Errors: `not_found`, `conflict` (archived bot), `invalid` (field
  `audio`, also for a recording that holds no words, or `content_type`),
  `unavailable`.

### `GET /v1/bots/{id}/voice` (WebSocket)

One spoken conversation with one of the caller's bots. Its origin rule, auth
message, session lifetime, error frames, pings and close statuses are those
of the screen socket.

**Modes.** Open `GET /v1/bots/{id}/voice?mode=<mode>`. A missing or unknown
`mode` answers 400 `invalid`, field `mode`, before the upgrade.

- `pipeline`: the speech endpoint transcribes each utterance, which is
  posted to the bot as a message, so it joins or starts the bot's task.
  Each answer of the bot is spoken sentence by sentence as it is posted.
  The chat shows both as `message.posted`. While the bot's task is under
  way, the bot's model first checks whether the words say to stop the task
  or to deny the card it waits on; words that do are not posted. Its tokens
  are logged as `usage.recorded` with the conversation's `session_id`,
  and count toward the monthly budget but not toward the task's steps.
- `realtime`: the realtime model talks with the person, starting from the
  bot's instructions and memory. It hands every task to the bot as a message
  of the person's, and speaks the bot's answers. Each line it or the person
  speaks is logged as `voice.transcript`; a line the person interrupted is
  cut at what they heard. Its tokens are logged as `usage.recorded` with
  the realtime model and the conversation's `session_id`, and count toward
  the monthly budget.

Either way the bot's own agent does the work, under every rule a typed
message's task runs under.

**Client frames.** After the auth message:

- A binary frame is the next piece of what the person says: 2 to 48000
  bytes, whole samples.
- `{"type":"end_of_speech"}` ends an utterance in `pipeline`. Push to
  talk sends it when the person is done talking. One utterance holds at
  most 5 minutes, 14,400,000 bytes, as a recording does; the client ends it
  there. Audio past that gets an error frame with code `invalid`, field
  `audio`, and a close. `realtime` finds the ends itself and ignores
  it.
- `{"type":"barge_in","reply_id":"...","played_ms":1200}` stops the
  reply being spoken: the person spoke over it or tapped. The task goes on.
- `{"type":"played","reply_id":"...","played_ms":5400}` says the client
  played that much of a reply and stopped, at its end or after a
  `silence`.

`played_ms` is 0 or more. A reply heard is the lesser of what the client
played and what the server sent. A text frame longer than 4 KiB closes the
socket with status 1009. A frame of another shape gets an error frame with
code `invalid` and a close. While the server is busy with what came before,
such as a transcription, it holds what the client sends after it: up to
14,400,000 bytes in up to 16,384 frames. A frame past that gets an error
frame with code `rate_limited` and a close.

**Server frames.**

- `{"type":"state","state":"listening","task_id":"..."}`: `state` is
  `listening`, `thinking` or `speaking`. `task_id` is the bot's task
  the conversation follows, absent before its first: the bot's open task,
  whether the conversation, a typed message or a routine started it.
- `{"type":"reply","reply_id":"..."}` starts a reply. The binary frames
  after it are its audio, to play in order.
- `{"type":"reply_end","reply_id":"..."}`: every piece of the reply was
  sent. Answer `played` once it has played.
- `{"type":"silence","reply_id":"..."}`: stop playing the reply now and
  drop what is held of it. Answer `played`. It names only the reply
  started last; a reply whose `reply_end` came gets none.
- `{"type":"denied","approval_id":"..."}`: the person denied that card by
  voice in this conversation. The events socket carries its
  `approval.decided` as for any person's deny.

**Endings.** These are those of the events socket. A server without a speech
endpoint, or without a realtime model for `realtime`, sends an error frame
with code `unavailable` and a message that names the fix, then closes with
status 1013. So does a speech endpoint or realtime model that stops
answering, and a realtime conversation whose account has used up the
month's token budget. A speech endpoint that sends nothing for 15 seconds
while it speaks a sentence, before its audio or within it, or for 2
minutes while it transcribes, has stopped answering.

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
version 1 but `approval.requested`, `approval.decided` and
`usage.recorded`, at version 2. The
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
| `usage.recorded` | `{"bot_id","account_id","task_id"?,"session_id"?,"model":{"provider","id"},"tokens":{"input","cached_input","output"}}`. `input` includes `cached_input`. Exactly one of `task_id` and `session_id` is present: `session_id` names the [voice](#voice) conversation that spent the tokens: a `realtime` conversation's replies, or a `pipeline` conversation's check of whether the words stop the task or deny its card. `voice.transcript` names it the same way. |
| `routine.run_started` | `{"routine_id","run_id","trigger_id"?,"test"?,"task_id"}`: a run started its task. `trigger_id` is absent and `test` true for a Test. |
| `routine.run_finished` | `{"routine_id","run_id","outcome","failure"?,"skip"?}`, once for each run, as the run answer of [Routines](#routines) has them. A skipped run, or one that failed before its task, has no `routine.run_started`. |
| `routine.pause_changed` | `{"routine_id","paused_by"?}`: `paused_by` is `owner`, `run_limit` or `budget`, and absent when the routine runs again. |
| `memory.proposed` | `{"entry_id","kind","proposed_by"}`: an entry waits for the owner's decision. It carries no text; read the entry from [Memory](#memory). |
| `memory.decided` | `{"entry_id","state"}`: `state` is `active` (approved) or `rejected`. |
| `mcp.elicitation_requested` | See [MCP questions](#mcp-questions). |
| `mcp.elicitation_closed` | See [MCP questions](#mcp-questions). |
| `channel.state_changed` | `{"channel_id","kind","state","problem"?}`: a check or a connection moved the channel to `state`, with `problem` exactly for `failed`, as the channel answer of [Channels](#channels) has them. |
| `channel.task_started` | `{"channel_id","kind","message_id","task_id","from"}`: a message the channel received started the task. `from` is the sender as the service names them: outside content, never the person's words. |
| `attention.raised` | `{"attention_id","kind","subject_id","title","body"}`. See [Attention](#attention). |
| `attention.escalated` | `{"attention_id","stage"}`: `stage` is `pushed` or `emailed`, the rung taken. |
| `attention.ended` | `{"attention_id","subject_id","outcome"}`: `outcome` is `acknowledged` or `resolved`. |
| `voice.transcript` | `{"session_id","from","text","cut"?}`: one line of a `realtime` [voice](#voice) conversation. `from` is `user` (the person said it) or `assistant` (the realtime model spoke it). `cut` is `true` on a line the person interrupted, whose `text` holds only what they heard. Vault values in `text` are masked. |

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
| `target` | Where the call acts, written for a person: a domain, a recipient, or a file with its diff. A file write's target is the path, then a line, then one unified diff hunk of the file's text against the text the call writes; for a new file, or one too long to compare, the whole text the call writes. An MCP call's target is its server's URL or command, then a line, then `Arguments: ` and the JSON arguments the call sends, the first 4 KiB of them with a line saying the rest was cut. Vault values in it are masked. |
| `vault_item` | The name of the vault item the call would use. Absent when it uses none. |
| `review` | Auto Review's verdict: `{"verdict","reason"}`. `verdict` is `allow`, `ask` or `deny`, and `reason` is the review model's words. Absent when Auto Review did not run. |
| `taint` | Why the turn that planned the call is tainted: the outside content it read, such as a page. Absent when it read none. |
| `scope` | The rule scope an `always_allow` would save. Absent when the card offers no `always_allow`, as when an Ask-first rule raised it. |
| `expires_at` | When the card lapses: 30 days after a chat message's task raised it, 30 minutes after background work's. Absent only from a card an older server raised, which waits until it is decided. |

Show these fields in the card, with the time left when `expires_at` is present. Decide it with
[`POST /v1/approvals/{id}/decision`](#post-v1approvalsiddecision-auth).

#### `review.denied`

Auto Review denied a call: it did not run, raised no card, and ends with
`tool.finished` status `denied`. Show it in the chat.

| Field | Values |
|---|---|
| `action`, `target` | What the call does and where, as a card would say it. A file write's target is its path, without a diff, and an MCP call's its server's URL or command, without its arguments. |
| `reason` | Auto Review's reason, the review model's words. |

#### `approval.decided`

| Field | Values |
|---|---|
| `verdict` | `allow_once`, `always_allow` or `deny`. |
| `rule_id` | The Allow rule an `always_allow` saved. Present only for `always_allow`. |
| `source` | `person`, `expiry`, `stop` or `abandoned`: the server stopped or the task failed while the card waited, so the call can no longer run. |
