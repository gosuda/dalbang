# dalbang

A source-available, self-hosted alternative to Grok Bot, written in Go. Unofficial; not affiliated with xAI.

dalbang is being built so that each AI agent owns a persistent Linux desktop on hardware you run. It will have approvals, a credentials vault, routines, MCP, voice, and Slack, Teams and X channels, on xAI, OpenAI and Anthropic models. What works today: one gate command, a client for the desktop's screen protocol, the desktop image recipe, first run (accounts, sessions, invites, the setup claim, and serving on loopback, behind a reverse proxy or with ACME), Wave 3: bots that run tasks in a bounded agent loop on xAI, OpenAI and Anthropic models, with tools, approval cards and a token budget, and a Flutter client for chat, approvals and the live view; Wave 4: approval rules with Auto Review, the credentials vault with Secure Forms, sealed checkpoints, and the client screens for them; and Wave 5: each bot's memory, routines that run on schedules, webhooks, page watches and email, a skill library, MCP servers, published pages, and the client screens for them; and Wave 6: dictation, voice memos and spoken conversations with any bot, on the server and in the client.

- **Owned screen protocol client:** `internal/out/rfb` speaks RFB (RFC 6143, the VNC protocol) over any stream. It decodes Raw, CopyRect and ZRLE, follows DesktopSize, ExtendedDesktopSize and cursor updates, and authenticates with VNC Authentication. Its tests run against `internal/fake/rfbserver`, which is written from the RFC rather than from the client, except for VNC Authentication: the fake server checks the response with the client's own `vncauth` package, whose tests hold it to published DES vectors.
- **Screenshots after the screen settles:** `Client.Settle` returns the frame once updates stop, within a time limit, so a screenshot shows the screen after an action and not during it.
- **A desktop image without Google Chrome:** Ubuntu 24.04, XFCE and TigerVNC with Chromium from the xtradeb PPA, because the Chrome package's licence forbids redistribution. In the Wave 0 spike the linux/amd64 image unpacked to 1.36 GB and idled at 264.5 MiB under Docker, or 608.8 MiB with Chromium open ([receipts](docs/spikes.md)).
- **Closed sign-up:** a one-time setup token in the operator log claims the first admin account, and everyone else joins by invite. Passwords are stored as argon2id hashes and tokens only as SHA-256 hashes. Refresh tokens rotate on every use, and replaying an old one revokes the session.

```console
$ scripts/gates.sh
ok  	gosuda.org/dalbang/internal/out/rfb	20.769s
...
No vulnerabilities found.
gglint: config gglint.toml
gglint: 0 findings in 0 files (mode strict)
summary: strictness=standard ... findings=0 blocker=0 critical=0 major=0 minor=0 info=0 ...
```

## Contents

- [Install](#install)
- [Quick start](#quick-start)
- [Features](#features)
- [Usage](#usage)
- [Development](#development)
- [License](#license)

## Install

dalbang has no release yet, so it runs from a source checkout. To run your own instance, follow [docs/self-host.md](docs/self-host.md): host requirements, the desktop image, TLS, the first admin, invites, upgrades, backups and troubleshooting. To work on dalbang, you need:

- Go 1.27.5 or newer, as `go.mod` says.
- On Linux, a C compiler, gcc or clang: `go test -race` needs cgo there. macOS needs none.
- `/usr/bin/python3`, 3.9 or newer: the Files tests run the guest program on the host.
- git, curl, tar, and `sha256sum` or `shasum`. The gate script uses them to fetch and check sloplint.
- Docker with buildx, only to build the desktop image.
- Network access. Go modules and the sloplint release are fetched once, and govulncheck fetches the Go vulnerability database on every run.

From the root of the checkout, install the pinned sloplint into `.cache/tools`. The command checks the download's SHA-256, then runs every gate once:

```sh
scripts/gates.sh tools
```

## Quick start

Run every gate. This is the same command the pre-commit hook and CI run:

```sh
scripts/gates.sh
```

It ends with exit status 0 when go vet, `go test -race`, linux/amd64 and darwin/arm64 cross-builds, govulncheck, gglint and sloplint all pass. The Flutter client has its own gate, `scripts/client-gates.sh`, which needs Flutter 3.50.2 and Chrome and runs `flutter analyze`, `flutter test`, the web platform's tests in Chrome and the web build, plus the macOS build when the gate itself runs on macOS; CI runs it on pull requests that touch the client.

CI runs as GitHub Actions workflows on [Depot runners](https://depot.dev/docs/github-actions/runner-types), except pull requests from forks, the image publish job and the end-to-end job, which the workflows route to GitHub's own runners. The end-to-end job needs `kcmp(2)`, which Depot's kernel lacks. That routing is not a security boundary: [SECURITY.md](SECURITY.md#ci-on-depot-runners) lists the settings that are. [`pr.yml`](.github/workflows/pr.yml) runs the gates on every pull request. [`image.yml`](.github/workflows/image.yml) builds the desktop image for linux/amd64 and linux/arm64, each on a runner of its own architecture. [`e2e.yml`](.github/workflows/e2e.yml) builds the image and runs the end-to-end tests, the tests that set `DALBANG_E2E=1`, on pushes to `main`, every night and on demand. It uses the kvm backend when the runner has a usable `/dev/kvm` and systrap otherwise, and its job summary names the backend.

## Features

What works now:

| Part | Where |
|---|---|
| Gates: go vet, `go test -race`, linux/amd64 and darwin/arm64 cross-builds, govulncheck, gglint (strict), sloplint (standard) | [`scripts/gates.sh`](scripts/gates.sh) |
| RFB client with VNC Authentication and the settle rule | `internal/out/rfb` |
| Desktop image recipe: patches over xfce-novnc and licence notices | [`image/`](image/README.md) |
| Chromium boot files: a managed policy (no password saving or autofill, QUIC off) and a wrapper that opens DevTools on loopback | `internal/out/gvx/boot` |
| Accounts with argon2id passwords, closed sign-up and the setup claim | `internal/app`, `internal/dal` |
| Sessions with rotating refresh tokens, and invites | `internal/app`, `internal/dal` |
| Serving on loopback until TLS is set up, then behind a reverse proxy or with ACME | `internal/in/http` |
| Each account's computer: wake, hibernate, reset and recover, settled at start and hibernated at stop | `internal/app` |
| The computer backend: each desktop in a locked gvx worker of its own, which boots the desktop itself, with the account's volumes and checkpoints on disk. Each checkpoint is sealed with its owner's vault key as it is written. A restore unpacks it to disk in plaintext, since gvx restores only from files, and removes it once the worker has read it | `internal/out/gvx` |
| The live screen: tiles over a WebSocket, with a screen lease the server holds | `internal/app`, `internal/in/http`, `internal/out/rfb` |
| Teams: organisations with owner, manager and member roles bounding every route, Team Bots members chat with (a chat's memory proposals wait for the Team Bot's owner), skills published to the team, single sign-on with a team's OpenID Connect provider, the team's audit log and Action Recording exported over OTLP, and daily retention of messages | `internal/app`, `internal/in/http`, `internal/out/oidc`, `internal/out/otel` ([API](docs/api.md#teams)) |
| A team's policy over its members' computers, set when each computer starts: guest TCP in one of four network modes, checked by TLS server name, HTTP Host and address, and no guest UDP past the sandbox's resolver; shell commands as root, each on a card; and a daily pass that destroys a computer unused for the team's period | `internal/app`, `internal/out/gvx` ([API](docs/api.md#teams)) |
| Files: list, download and upload the computer's files under `/home/ubuntu` and `/workspace` with the desktop user's rights, never through a symbolic link; an upload replaces its file at once or not at all | `internal/app`, `internal/in/http` ([API](docs/api.md#files)) |
| Browser driving over the Chrome DevTools Protocol, offered to bots whose computer runs | `internal/out/cdp` |
| Bots: create, list, update and archive; chat, and each bot's events over a WebSocket | `internal/app`, `internal/in/http` ([API](docs/api.md)) |
| The agent loop: one runner per task, at most 50 model calls, stop from any state, backoff while a provider is down, and open tasks resumed at start | `internal/app` |
| Tools: computer (a function, Anthropic's computer toolset or OpenAI's computer tool), browser (opened on the desktop when the call needs it), shell and files, and image and video generation saved in the computer's `~/Downloads` (all with a computer), and fetch | `internal/app`, `internal/out/fetch`, `internal/out/media` |
| Approvals: every tool call runs only with a grant for its exact arguments. Built-in and account rules, Auto Review and the decision table in [the API](docs/api.md#approvals) decide which calls ask on a card; a gated call, such as a shell command that pushes, installs or deletes recursively, always asks. A card's allow_once or always_allow makes the grant, always_allow saves an Allow rule, and a card lapses after 30 minutes when background work raised it and after 30 days when a chat request did | `internal/app`, `internal/app/approval` |
| The credentials vault: values sealed with a key per account, filled into the browser or given to one command by reference after a card, masked in everything a model reads; Secure Forms ask the owner for a missing value | `internal/app`, `internal/out/cdp` |
| Model adapters: xAI and OpenAI over the Responses API, Anthropic over the Messages API, with provider web and X search | `internal/out/responses`, `internal/out/anthropic` |
| A monthly token budget per account, and each account's usage this month against it | `internal/app` |
| The server's status for clients: whether the instance is claimed, and a warning when the disk under `data_dir` is nearly full | `internal/app`, `internal/out/disk` |
| Memory: entries a bot writes with its memory tools go into every later turn of the bot; a tainted turn's write asks first and is marked untrusted, and the owner lists, edits and deletes entries | `internal/app` ([API](docs/api.md#memory)) |
| Routines: a bot's work on schedules (cron or RRULE), webhooks with a key, page watches and new email, each run a background task, at most one run per routine every 5 minutes and 300 per account an hour. A schedule fires once per time across restarts; page text, mail and webhook bodies reach a run as outside content | `internal/app`, `internal/out/imap` ([API](docs/api.md#routines)) |
| Skills: an account's library of instructions with files, which bots list and load through tools | `internal/app` ([API](docs/api.md#skills)) |
| MCP servers over Streamable HTTP, SSE or stdio on the account's computer, with a vault bearer token or OAuth; their tools go through approvals, and their questions go to the person | `internal/app`, `internal/out/mcp` ([API](docs/api.md#mcp-servers)) |
| Pages: Markdown or HTML a bot publishes, private, to the server's accounts or by link, served at `/p/<id>` in a sandbox that runs no script | `internal/app`, `internal/in/http` ([API](docs/api.md#pages)) |
| Channels: a bot answers Slack (Socket Mode, an app per bot), Microsoft Teams (Bot Framework, at the public HTTPS origin), a mailbox (IMAP and SMTP) and posts that mention the deployment's X account from people who linked theirs. Inbound messages are outside content, and every reply asks first | `internal/app`, `internal/out/slack`, `internal/out/botframework`, `internal/out/imap`, `internal/out/smtp`, `internal/out/x` ([API](docs/api.md#channels)) |
| Meetings: the computer's browser joins a Google Meet, Teams or Zoom meeting on the web, camera and microphone off, and reads its captions; the bot neither hears nor speaks | `internal/app`, `internal/out/cdp` ([API](docs/api.md#meetings)) |
| The Flutter client: sign-in, bots, chat, approval cards, Secure Forms, the vault, rules, files, the live view, memory, routines, skills, MCP servers, pages, voice, channels, teams, Team Bots, team policy and single sign-on; the web build is checked on every client change, and the macOS build is checked when the gate runs on macOS | [`app/`](app) |
| Voice: dictation, voice memos and spoken conversations with any bot, through a speech endpoint (`speech.base_url`) or, as an opt-in, a realtime model (`speech.realtime_model`); a conversation may deny a card or stop a task, never allow | `internal/app`, `internal/in/http` ([API](docs/api.md#voice)) |
| The web client embedded in the binary and served at `/`, from the API's own origin | `internal/in/web` |

What does not exist yet:

- Release packaging and CORS: the macOS client builds only as an ad-hoc signed local build, and the web client works only from the server's own origin.
- Answering an MCP server's questions in the client; the API takes the answers.
- Release binaries and a published desktop image. The image has been built for linux/amd64 only.

## Usage

### Run the gates

`scripts/gates.sh` runs from any directory in the checkout. Turn on the pre-commit hook so that every commit runs it:

```sh
git config core.hooksPath .githooks
```

The hook checks the whole working tree, not only the staged change.

### Build the desktop image

[`image/README.md`](image/README.md) lists the patches and the build commands. The build clones the pinned upstream recipe into `.cache/image/src`, applies the patches in order, and runs `docker buildx build`.

### First run

Build the server and start it:

```sh
go build -o bin/dalbang ./cmd/dalbang
bin/dalbang serve
```

It starts without a model provider, and then offers no model: creating a bot fails with an invalid `model` until a provider has an API key and its models are listed, as [Configuration](#configuration) shows. The server keeps its data in `./data` and listens on `127.0.0.1:8080`. It logs JSON lines to stderr; a fatal error is the exception, a last plain-text line `dalbang serve: ...` followed by exit status 1. SIGINT or SIGTERM stops the binary cleanly, with exit status 0.

Sign-up is closed, so the first account comes from a setup token. On an unclaimed instance the server writes one to its log as it starts: find the log line with the `setup_token` field. Each start of an unclaimed instance writes a new token, and only the latest works. Send it as `token`, with the email, name and password of the first admin; the password needs at least 15 characters:

```sh
curl -sS http://127.0.0.1:8080/v1/setup -H 'Content-Type: application/json' -d '{
  "token": "PASTE-THE-SETUP-TOKEN",
  "email": "admin@example.com",
  "name": "Admin",
  "password": "correct horse battery staple"
}'
```

The answer is a session: `access_token`, `access_expires_at`, `refresh_token` and `refresh_expires_at`. Later, sign in for a new session:

```sh
curl -sS http://127.0.0.1:8080/v1/sessions -H 'Content-Type: application/json' -d '{
  "email": "admin@example.com",
  "password": "correct horse battery staple"
}'
```

An admin then invites everyone else. An invite can be bound to one email address, and the invite code creates the account. The server sends notification email only to a confirmed address: one that an invite names, that the operator gave with the setup token, or that its holder confirmed with the link the server mails to it, which takes the relay below and `listen.public_origin`.

### The web client

The server serves the Flutter web client at `/`, from the same origin as the API, so the client needs no CORS. It is compiled into the binary with `go:embed`. The build output is not committed, so build the client into the embed directory before you build the server. This needs Flutter 3.50.2:

```sh
scripts/build-web.sh
go build -tags release -o bin/dalbang ./cmd/dalbang
```

`scripts/build-web.sh` runs `flutter build web` in `app/` and copies `app/build/web` to `internal/in/web/dist/web`. The `release` tag makes the build fail when that directory lacks a web build. A plain `go build` still succeeds without one, and its binary answers `/` with a page that says the client is missing and names the command that builds it.

- **Routes.** The API keeps every route, `/p/` and the whole `/v1/` tree, where an unknown path answers `not_found`. Every other `GET` or `HEAD` path gets a file of the client. A path without a file extension that names no file is a route of the client and gets `index.html`. A missing path with an extension gets 404.
- **Caching.** The build puts content hashes in the names of its entrypoint and assets. `precache_manifest.json` lists these files, and they are served with `Cache-Control: public, max-age=31536000, immutable`. Every other file is served with `no-cache` and an `ETag`, including `index.html`, `flutter_bootstrap.js`, `flutter_service_worker.js` and CanvasKit. A browser therefore picks up a new build on its next load.
- **Headers.** Every file comes with `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer` and a Content-Security-Policy. The policy allows only the server's own origin, plus three exceptions that the client needs:
  - `'wasm-unsafe-eval'`, for the CanvasKit renderer.
  - Inline styles, for the elements that the engine writes.
  - `https://fonts.gstatic.com`, for the fallback fonts that the engine loads for scripts its bundled fonts lack.

  The policy also sets `frame-ancestors 'none'`, so no other site can frame the client. The client is built with `--csp`, so its compiled code needs no `eval`.
- **WebSockets.** The client connects back to the origin that served it. That origin must be `listen.public_origin`, or the server refuses the live screen and the bot events.

### The macOS client

On macOS with Flutter 3.50.2 and Xcode, build the local client with:

```sh
cd app
flutter build macos --release
```

The app is `app/build/macos/Build/Products/Release/dalbang.app`. It takes the server's address on its first screen, and signs in through the system browser. The build is ad-hoc signed, so macOS can ask for the login keychain password before the app restores a session. There is no Developer ID signed or notarized release package yet.

### API

Each request body is one JSON object sent with `Content-Type: application/json`, holding only the fields listed; anything else gets status 400. A route marked bearer takes `Authorization: Bearer <access_token>`. An error answer is a JSON object with `code`, `message`, `request_id` and, for a bad field, `field`.

| Route | Auth | Body | Answer |
|---|---|---|---|
| `POST /v1/setup` | none | `token`, `email`, `name`, `password` | 201 and a session for the first admin |
| `POST /v1/sessions` | none | `email`, `password` | 201 and a session |
| `POST /v1/sessions/refresh` | none | `refresh_token` | 200 and the next session. The old tokens stop working, and presenting the old refresh token again revokes the session |
| `DELETE /v1/sessions/current` | bearer | none | 204; the session ends |
| `GET /v1/me` | bearer | none | 200 and the account: `id`, `email`, `name`, `role`, `created_at` |
| `POST /v1/invites` | bearer, admin | `role` (`admin` or `member`) and an optional `email` | 201 and the invite, with its `code` and `expires_at` |
| `POST /v1/invites/accept` | none | `code`, `email`, `name`, `password` | 201 and a session for the new account |
| `PUT /v1/me/email`, `POST /v1/email-confirmations`, `POST /v1/email-confirmations/confirm` | bearer, but none for the last | `email` and `password`; none; `token` | The caller's address, replaced and unconfirmed; the link that confirms it, mailed; the address, confirmed; see [`docs/api.md`](docs/api.md#email-confirmation) |
| `GET /v1/computer` | bearer | none | 200 and the caller's computer: `state`, `since`, and `detail` or `failure` when they apply |
| `POST /v1/computer/wake`, `/hibernate`, `/reset`, `/recover` | bearer | none | 200 and the computer once the change is done |
| `GET /v1/computer/screen` | in the first message | WebSocket | The caller's screen, live, and control of it under a lease. The doc comment on `viewScreen` in [`internal/in/http/screen.go`](internal/in/http/screen.go) is its wire format |
| `GET /v1/computer/files`, `GET` and `PUT /v1/computer/files/content` | bearer | | The caller's computer's files under `/home/ubuntu` and `/workspace`: list a folder, download a file and upload one; see [`docs/api.md`](docs/api.md#files) |
| `GET /v1/version` | none | none | 200, with `server` (the build version) and `api` (the API version) |
| `GET /healthz` | none | none | 200 while the server runs |
| `GET /readyz` | none | none | 200 when the server can reach its storage |
| `GET /` and any other path outside `/v1/` | none | none | The web client; see [The web client](#the-web-client) |
| `/v1/models`, `/v1/bots`, `/v1/tasks`, `/v1/approvals`, `/v1/images` | bearer | | Bots, their chats and tasks, approval cards and images; [`docs/api.md`](docs/api.md) describes each route |
| `/v1/rules` | bearer | | The built-in rules and the account's own Allow and Ask-first rules, which the account lists, creates, updates and deletes; see [`docs/api.md`](docs/api.md) |
| `/v1/vault/items`, `/v1/secure-forms` | bearer | | The vault, whose values go in and never come out, and the Secure Forms bots ask with; see [`docs/api.md`](docs/api.md) |
| `/v1/bots/{id}/memory`, `/v1/memory` | bearer | | A bot's memory, which its owner lists, edits, decides and deletes; see [`docs/api.md`](docs/api.md#memory) |
| `/v1/bots/{id}/routines`, `/v1/routines` | bearer | | Routines with their triggers, Test and run history; see [`docs/api.md`](docs/api.md#routines) |
| `POST /v1/hooks/{trigger_id}` | the trigger's key as bearer | any bytes, at most 64 KiB | 202 and the run it started or skipped |
| `/v1/skills` | bearer | | The account's skill library; see [`docs/api.md`](docs/api.md#skills) |
| `/v1/mcp-servers`, `/v1/mcp-elicitations`, `/v1/mcp/oauth/finish`, `GET /v1/mcp/oauth/callback` | bearer, but none for the callback | | MCP servers, their sign-in, and answers to their questions; see [`docs/api.md`](docs/api.md#mcp-servers) |
| `/v1/pages` | bearer | | The pages of the caller's bots; see [`docs/api.md`](docs/api.md#pages) |
| `/v1/channels`, `/v1/bots/{id}/channels`, `POST /v1/bots/{id}/x-link`, `POST /v1/x/oauth/finish` | bearer | | A bot's channels with their Test, and the link of the caller's X account and its finish; see [`docs/api.md`](docs/api.md#channels) |
| `POST /v1/channels/{id}/teams/activities` | Bot Framework's signed token as bearer | an activity | 200 once stored; see [`docs/api.md`](docs/api.md#channels) |
| `GET /v1/x/oauth/callback` | none | none | X's redirect of an X link, a page that hands the link to the client that started it |
| `GET /p/{id}` | none, or bearer | none | A published page, for whoever its access lets read it |
| `GET /v1/bots/{id}/events` | in the first message | WebSocket | A bot's events, live; see [`docs/api.md`](docs/api.md) |
| `POST /v1/speech/transcriptions`, `POST /v1/bots/{id}/voice-memos` | bearer | `audio/pcm`, at most 5 minutes | Dictation, and a voice memo posted to a bot; see [`docs/api.md`](docs/api.md#voice) |
| `GET /v1/bots/{id}/voice?mode=` | in the first message | WebSocket | A spoken conversation with a bot, `pipeline` or `realtime`; see [`docs/api.md`](docs/api.md#voice) |
| `GET /v1/usage` | bearer | none | 200 and the caller's tokens this calendar month in UTC, with the monthly budget and whether it is reached |
| `GET /v1/server` | none | none | 200 and `setup_claimed`, so a client shows the first-run screen on an unclaimed instance |
| `GET /v1/server/status` | bearer | none | 200, with `voice` (`available` when the config names a speech endpoint, else `unavailable`), `realtime` (`available` when it names a realtime model too) and `disk` (`nearly_full` below 10 GiB or a tenth of the disk free under `data_dir`, else `ok`) |

A client may send `Dalbang-Api: 1`; a `/v1/` request with any other value gets 400.

Without `computers.image` the server has no computer backend. Every `/v1/computer` route then answers 503 with code `unavailable`, and the live screen sends an error frame with that code and then closes. The message says why and what the operator must do.

### Configuration

Settings go in `dalbang.toml` in the working directory, or in the file that `-config` names. The file is optional, and the server refuses keys it does not know. An environment variable overrides each key: `DALBANG_`, then the key path in capitals with dots as underscores, such as `DALBANG_LISTEN_MODE`.

| Key | Default | What it sets |
|---|---|---|
| `data_dir` | `data` | The directory of the database, of the computers' volumes, checkpoints and image layer cache, and of the ACME cache unless `listen.acme_cache_dir` names another |
| `listen.mode` | `loopback` | `loopback`; `proxy`, plain HTTP for a reverse proxy on the same host; or `acme`, HTTPS with certificates from Let's Encrypt |
| `listen.addr` | `127.0.0.1:8080`, or `:443` in acme mode | The API address. In loopback and proxy mode its host must resolve to loopback addresses only, and proxy mode also takes the absolute path of a Unix socket |
| `listen.acme_hosts` | none | acme mode: the host names to get certificates for. The environment variable takes them separated by commas or spaces |
| `listen.acme_cache_dir` | `<data_dir>/acme` | acme mode: the ACME account key and the certificates |
| `listen.acme_http_addr` | `:80` | acme mode: HTTP-01 challenges, and redirects to HTTPS |
| `listen.public_origin` | `http://` and `listen.addr` in loopback mode, none otherwise | Where browsers reach the server, as `https://host` with an optional port. The WebSockets, the live screen and the bot events, refuse pages of any other origin, and with none they refuse every page; clients that are not browsers send no origin and pass. It also makes the MCP OAuth redirect address, `/v1/mcp/oauth/callback`, and the single sign-on callback address, so outside loopback mode an OAuth MCP server needs it, and without one the server offers no single sign-on |
| `listen.trusted_proxies` | none | The reverse proxies whose `X-Forwarded-For` header the server believes, as CIDR prefixes in canonical form such as `127.0.0.1/32`; the environment variable takes them separated by commas or spaces. A sign-in start is counted against its client address: the address of the connection, which behind a proxy is the proxy's own, or, when the connection comes from a listed proxy, the nearest address in the header that no listed proxy holds. A connection over a Unix socket counts as coming from `127.0.0.1`. List only proxies you run, since a listed address can name any client |
| `providers.xai.api_key` | none | The xAI key. `providers.openai` and `providers.anthropic` take the same keys. A provider without a key offers nothing |
| `providers.xai.api_key_env` | none | In place of `api_key`: the name of the environment variable that holds the key |
| `providers.xai.base_url` | the provider's API | The endpoint, for a gateway in front of the provider |
| `providers.xai.models` | none | The models offered, each a `[[providers.xai.models]]` table with `id` and what the model can do: `image_input`, `computer` (`functions`; `toolset` for Anthropic's computer toolset or `actions` for OpenAI's computer tool; or empty for none), `screenshot_long_edge` and `screenshot_pixels` (the largest screenshot it reads, needed with `image_input`), `web_search` and `x_search` (xAI only). A provider with a key needs at least one, unless the key pays only for the realtime model or a media model. The environment cannot set them |
| `default_model` | the first model listed | The model clients offer first, as `provider/id` |
| `auto_review_model` | each bot's own model | The model Auto Review asks, as `provider/id`. It must be listed under a provider with a key |
| `monthly_token_budget` | `0`, none | The most tokens each account's bots may use in a calendar month (UTC) |
| `speech.base_url` | none | The speech endpoint's API root, `/v1` included: OpenAI, xAI or a local server. Without it the server takes no voice |
| `speech.api_key`, `speech.api_key_env` | none | The speech endpoint's key, or the name of the environment variable that holds it. A local server may take none |
| `speech.dialect` | `openai` | `openai` for `/audio/transcriptions` and `/audio/speech`, or `xai` for `/stt` and `/tts` |
| `speech.transcription_model`, `speech.speech_model`, `speech.voice` | none | The models that transcribe and speak, and the voice. The `openai` dialect needs all three; `xai` takes no speech model |
| `speech.realtime_model` | none | The realtime voice model, as `xai/...` or `openai/...`, which its provider's key pays for. It needs `speech.base_url` |
| `speech.realtime_voice` | the provider's | The realtime model's voice |
| `speech.realtime_transcription_model` | none | The model that transcribes the person in a realtime conversation. OpenAI's realtime models need one; xAI's transcribe without one, and `grok-transcribe` adds live updates |
| `media.image`, `media.video` | none | The image and video models of the media tools, as `provider/model`: `xai` or `openai` for images, `xai` for videos. Their provider's key pays for them |
| `computers.image` | none | The desktop OCI archive. Without it the server runs no computers. Computers run on Linux and on macOS on Apple silicon |
| `computers.platform` | `kvm` on Linux, `hvf` on macOS | The gvx backend: `kvm` or `systrap` on Linux, `hvf` on macOS on Apple silicon |
| `computers.lan_allowlist` | none | The private ranges, as CIDR prefixes in canonical form such as `192.168.1.0/24`, that every computer may reach where its team's network mode admits them, such as a NAS or an intranet; the environment variable takes them separated by commas or spaces. Each lies inside 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16 or fc00::/7 and clear of the guest's own network 10.0.2.0/24, or the server refuses to start. Under `allowlist_only` a listed address still needs a team rule that matches it. With none, no computer reaches a private address. A list turns gvx's LAN isolation off, which [SECURITY.md](SECURITY.md) explains: list the narrowest ranges, such as one NAS's `/32`, and none that holds the host's own address. The server's own fetches, mailbox reads and MCP calls ignore it. Needs `computers.image` |
| `vault.identity_file` | none | The file that holds the server's age post-quantum identity, `AGE-SECRET-KEY-PQ-1...`, as `age-keygen` writes it. It wraps every account's vault key, which seals the vault and the computers' checkpoints, so keep it outside `data_dir` and never lose it. Computers, MCP servers and email triggers need it; without it the vault and MCP server routes answer 503, and a routine with an email trigger is refused. The config never holds the identity itself |
| `vault.identity_env` | none | In place of `identity_file`: the name of the environment variable that holds the identity |
| `x.account_id` | none | The X user ID of the deployment's own X account, whose mentions reach the bots of people who linked their X accounts. Without it the server reads no X. With it, the vault identity and `listen.public_origin` are needed; see [`docs/self-host.md`](docs/self-host.md) |
| `x.client_id` | none | The X app's OAuth 2.0 client ID |
| `x.client_secret_env`, `x.bearer_token_env`, `x.refresh_token_env` | none | The names of the environment variables that hold the X app's client secret, its app-only bearer token, and the refresh token of the account's own sign-in, which posts the replies. The config never holds them, and each holds at least 8 bytes or the server refuses to start, since no mask could hide a shorter secret when X echoes it |
| `telemetry.endpoint` | none | The OTLP/HTTP logs URL of the operator's OpenTelemetry collector, such as `https://collector.example.com:4318/v1/logs`, which gets the audit log and Action Recording. It is https, or http to a loopback host. Without it nothing is exported |
| `telemetry.headers_env` | none | The name of the environment variable that holds the headers of every export request, often the collector's credential, as `OTEL_EXPORTER_OTLP_HEADERS` writes them: `key=value` pairs separated by commas, each part percent-encoded. The config never holds them |
| `mail.host` | none | The SMTP submission relay that sends notification email, the last rung of an escalation, to a confirmed address, and the link that confirms one. Without it the server sends none |
| `mail.port` | `465`, or `587` with `starttls` | The relay's port |
| `mail.tls` | `implicit` | `implicit` TLS from the first byte, or `starttls`. Either way the relay's certificate is verified, and a relay that offers no STARTTLS is refused |
| `mail.username` | none | The relay's sign-in, sent only over TLS |
| `mail.password_env` | none | The name of the environment variable that holds the relay's password. The config never holds the password itself |
| `mail.from` | none | The address notification emails come from |

The server listens only on loopback until TLS is configured. As an example, this `dalbang.toml` serves a public host name with ACME, reads the xAI key from `XAI_API_KEY`, offers one xAI model and makes images with xAI. The capabilities are the operator's to state; the values here are an example, not a provider's published limits:

```toml
default_model = "xai/grok-5"
monthly_token_budget = 50000000

[listen]
mode = "acme"
acme_hosts = ["dalbang.example.com"]
public_origin = "https://dalbang.example.com"

[providers.xai]
api_key_env = "XAI_API_KEY"

[[providers.xai.models]]
id = "grok-5"
image_input = true
computer = "functions"
screenshot_long_edge = 1280
screenshot_pixels = 1024000
web_search = true
x_search = true

[media]
image = "xai/grok-imagine-image"
```

## Development

The layout follows a hexagonal service: business decisions in `internal/app`, contracts in `internal/port`, adapters under `internal/in` and `internal/out`.

| Path | Holds |
|---|---|
| `cmd/dalbang` | The `dalbang serve` command: config, wiring and the end-to-end tests; and `dalbang computer`, the worker that serve starts for each computer |
| `internal/port` | The contracts between the application and its adapters, the event log envelope and the error codes |
| `internal/port/porttest` | The conformance suite every storage implementation passes |
| `internal/app` | Enrollment, sessions, each account's computer and its live screen, bots and the agent loop, memory, routines, skills, MCP servers and pages |
| `internal/app/approval` | The grant a gated call needs, made only from a person's decision |
| `internal/dal` | SQLite storage and the event log |
| `internal/in/http` | The HTTP API and TLS serving |
| `internal/out/rfb` | The RFB client, and the screen dialer the app reaches a computer's screen with |
| `internal/out/cdp` | The Chrome DevTools Protocol client that drives a computer's browser |
| `internal/out/responses` | The model adapter for xAI and OpenAI over the Responses API |
| `internal/out/anthropic` | The model adapter for Anthropic over the Messages API |
| `internal/out/media` | Image and video generation with xAI and OpenAI |
| `internal/out/fetch` | The fetch tool's reader of public pages |
| `internal/out/egress` | The dialer that reaches public addresses only, for fetch, IMAP and MCP |
| `internal/out/imap` | The IMAP reader of email triggers |
| `internal/out/mcp` | The MCP client: its transports, tools and OAuth |
| `internal/out/disk` | The free and total space of the disk under the data directory |
| `internal/fake/model` | A scripted model for tests |
| `internal/fake/disk` | A disk meter for tests that reports the space it is given |
| `app` | The Flutter client; `scripts/client-gates.sh` is its gate |
| `docs/api.md` | The HTTP and WebSocket API for clients |
| `docs/self-host.md` | Running an instance: requirements, install, TLS, upgrades, backups and troubleshooting |
| `internal/fake/rfbserver` | An in-process RFB server for tests |
| `internal/fake/memrepo` | In-memory storage for tests |
| `internal/fake/computer` | An in-process computer host for tests, whose computers serve `internal/fake/rfbserver` |
| `internal/out/gvx` | The computer backend: the gvx worker, the desktop boot, checkpoints and volumes |
| `internal/out/gvx/boot` | Files the server writes into each desktop guest at boot |
| `image` | The desktop image recipe |
| `docs/spikes.md` | Receipts from the Wave 0 spikes |

### Contributing

Changes reach the default branch through pull requests. Read [CONTRIBUTE.md](CONTRIBUTE.md) for setup and the rules a change must meet, and [REVIEW.md](REVIEW.md) for how changes are reviewed. Coding agents also follow [AGENTS.md](AGENTS.md). Report vulnerabilities privately, as [SECURITY.md](SECURITY.md) describes.

## License

Sustainable Use License 1.0, the licence of [gosuda/dalgona](https://github.com/gosuda/dalgona); see [LICENSE](LICENSE). It allows use and changes for your own internal business, non-commercial or personal purposes, and free non-commercial redistribution; it is not an OSI open-source licence. [NOTICE](NOTICE) carries the MIT notice for the parts of `internal/out/rfb` derived from gen2brain/rfb. The desktop image built from `image/` contains third-party software under its own licences, listed in [`image/licenses/NOTICE`](image/licenses/NOTICE).
