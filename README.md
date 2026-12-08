# dalbang

An open-source, self-hosted alternative to Grok Bot, written in Go. Unofficial; not affiliated with xAI.

> **Pre-alpha: the agent does not exist yet.** This repository holds the foundation it will stand on. Nothing here is ready to deploy.

dalbang is being built so that each AI agent owns a persistent Linux desktop on hardware you run. It will have approvals, a credentials vault, routines, MCP, voice, and Slack, Teams and X channels, on xAI, OpenAI and Anthropic models. What works today is the base under that: one gate command, a client for the desktop's screen protocol, the desktop image recipe, and first run (accounts, sessions, invites, the setup claim, and serving on loopback, behind a reverse proxy or with ACME).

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

dalbang has no release and no public repository yet, so it runs from a source checkout. You need:

- Go 1.27.4 or newer, as `go.mod` says.
- On Linux, a C compiler, gcc or clang: `go test -race` needs cgo there. macOS needs none.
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

It ends with exit status 0 when go vet, `go test -race`, govulncheck, gglint and sloplint all pass.

## Features

What works now:

| Part | Where |
|---|---|
| Gates: go vet, `go test -race`, govulncheck, gglint (strict), sloplint (standard) | [`scripts/gates.sh`](scripts/gates.sh) |
| RFB client with VNC Authentication and the settle rule | `internal/out/rfb` |
| Desktop image recipe: patches over xfce-novnc and licence notices | [`image/`](image/README.md) |
| Chromium boot files: a managed policy (no password saving or autofill, QUIC off) and a wrapper that opens DevTools on loopback | `internal/out/gvx/boot` |
| Accounts with argon2id passwords, closed sign-up and the setup claim | `internal/app`, `internal/dal` |
| Sessions with rotating refresh tokens, and invites | `internal/app`, `internal/dal` |
| Serving on loopback until TLS is set up, then behind a reverse proxy or with ACME | `internal/in/http` |
| Each account's computer: wake, hibernate, reset and recover, settled at start and hibernated at stop | `internal/app` |
| The computer backend: each desktop in a locked gvx worker of its own, which boots the desktop itself, with the account's volumes and checkpoints on disk. Checkpoints are stored unencrypted | `internal/out/gvx` |
| The live screen: tiles over a WebSocket, with a screen lease the server holds | `internal/app`, `internal/in/http`, `internal/out/rfb` |
| Browser driving over the Chrome DevTools Protocol, not yet wired to a computer | `internal/out/cdp` |

What does not exist yet:

- Egress control for the computers, and encryption of their checkpoints.
- The agent loop and the model adapters for xAI, OpenAI and Anthropic.
- Approvals and the credentials vault.
- The client app, which will be Flutter.
- Memory, routines, skills, MCP and Pages.
- Voice.
- Channels: Slack, Teams, X and mail.
- Teams and enterprise features.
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

Build the server, then start it with one model key in the environment:

```sh
go build -o bin/dalbang ./cmd/dalbang
DALBANG_PROVIDERS_XAI_API_KEY=your-xai-key bin/dalbang serve
```

`DALBANG_PROVIDERS_OPENAI_API_KEY` and `DALBANG_PROVIDERS_ANTHROPIC_API_KEY` work the same way, and one key is enough. The server keeps its data in `./data` and listens on `127.0.0.1:8080`. It logs JSON lines to stderr; a fatal error is the exception, a last plain-text line `dalbang serve: ...` followed by exit status 1. SIGINT or SIGTERM stops the binary cleanly, with exit status 0.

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

An admin then invites everyone else. An invite can be bound to one email address, and the invite code creates the account.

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
| `GET /v1/computer` | bearer | none | 200 and the caller's computer: `state`, `since`, and `detail` or `failure` when they apply |
| `POST /v1/computer/wake`, `/hibernate`, `/reset`, `/recover` | bearer | none | 200 and the computer once the change is done |
| `GET /v1/computer/screen` | in the first message | WebSocket | The caller's screen, live, and control of it under a lease. The doc comment on `viewScreen` in [`internal/in/http/screen.go`](internal/in/http/screen.go) is its wire format |
| `GET /v1/version` | none | none | 200, with `server` (the build version) and `api` (the API version) |
| `GET /healthz` | none | none | 200 while the server runs |
| `GET /readyz` | none | none | 200 when the server can reach its storage |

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
| `listen.public_origin` | `http://` and `listen.addr` in loopback mode, none otherwise | Where browsers reach the server, as `https://host` with an optional port. The live screen refuses pages of any other origin, and with none it refuses every page; clients that are not browsers send no origin and pass |
| `providers.xai.api_key` | none | The xAI key. `providers.openai` and `providers.anthropic` take the same keys |
| `providers.xai.api_key_env` | none | In place of `api_key`: the name of the environment variable that holds the key |
| `computers.image` | none | The desktop OCI archive. Without it the server runs no computers. Computers run on Linux only |
| `computers.platform` | `kvm` | The gvx backend: `kvm`, or `systrap` on a host without KVM |

The server listens only on loopback until TLS is configured. As an example, this `dalbang.toml` serves a public host name with ACME and reads the xAI key from `XAI_API_KEY`:

```toml
[listen]
mode = "acme"
acme_hosts = ["dalbang.example.com"]
public_origin = "https://dalbang.example.com"

[providers.xai]
api_key_env = "XAI_API_KEY"
```

## Development

The layout follows a hexagonal service: business decisions in `internal/app`, contracts in `internal/port`, adapters under `internal/in` and `internal/out`.

| Path | Holds |
|---|---|
| `cmd/dalbang` | The `dalbang serve` command: config, wiring and the end-to-end tests; and `dalbang computer`, the worker that serve starts for each computer |
| `internal/port` | The contracts between the application and its adapters, the event log envelope and the error codes |
| `internal/port/porttest` | The conformance suite every storage implementation passes |
| `internal/app` | Enrollment, sessions, and each account's computer and its live screen |
| `internal/dal` | SQLite storage and the event log |
| `internal/in/http` | The HTTP API and TLS serving |
| `internal/out/rfb` | The RFB client, and the screen dialer the app reaches a computer's screen with |
| `internal/out/cdp` | The Chrome DevTools Protocol client that drives a computer's browser |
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

Apache License 2.0; see [LICENSE](LICENSE). [NOTICE](NOTICE) carries the MIT notice for the parts of `internal/out/rfb` derived from gen2brain/rfb. The desktop image built from `image/` contains third-party software under its own licences, listed in [`image/licenses/NOTICE`](image/licenses/NOTICE).
