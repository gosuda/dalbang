# Self-hosting dalbang

This guide takes one Linux host from nothing to a claimed dalbang instance: requirements, install, the desktop image, the config, TLS, the first admin, invites, upgrades, backups and troubleshooting. dalbang is pre-alpha, so run it only where losing its data does no harm.

Every command here was run on 2026-12-09 on the reference host: linux/amd64, kernel 7.0.0-44, Go 1.27.4, Flutter 3.50.2, Docker 29.10.1, jq and curl. The runs used a copy of this source tree in place of the clone. Port 8080 was taken there, so those runs set `DALBANG_LISTEN_ADDR` to another loopback port; the commands below use the default. Tokens in the recorded outputs are cut to `...`.

## Host requirements

| Need | Requirement | Evidence |
|---|---|---|
| OS and CPU | linux/amd64 | Verified: the [Wave 0 spikes](spikes.md) and the runs in this guide |
| | linux/arm64 | Unverified on hardware. The image recipe allows arm64 builds, and none has been built on an arm64 host |
| | macOS on Apple Silicon | Unverified on hardware. `serve` uses the gvx hvf backend there, but a macOS guest virtual machine reports no Hypervisor.framework support (`HV_UNSUPPORTED`) |
| Virtualization | `kvm`, the default on Linux: the user that runs dalbang needs read and write access to `/dev/kvm` | Verified. The desktop boots on both Linux backends ([spikes](spikes.md)) |
| | `systrap`, for a Linux host without KVM: `kernel.yama.ptrace_scope` must be 0 or 1 | Verified with `ptrace_scope` 1, outside a container. In a container, see [Troubleshooting](#troubleshooting) |
| | `hvf`, the backend on macOS on Apple silicon | Unverified on hardware. A macOS guest virtual machine answers `hv_vm_create` with `HV_UNSUPPORTED` |
| Memory | Each computer is capped at 6 GiB. A running computer with Chromium open on a blank page takes about 450 MiB of host memory on kvm and 425 MiB on systrap; see [Capacity](#capacity). With Chromium open and idle after the spike's pages, a desktop took at most 1.02 GB RSS on kvm and 1.89 GB on systrap. A hibernated computer takes no memory | Measured here; [spikes](spikes.md), boot row; the cap is `computerMemory` in `cmd/dalbang/computers_gvx.go` |
| Disk | The image archive takes 514 MB, and the layer cache that the first wake builds from it takes 1.5 GB in the data directory. Each computer has a home and a workspace volume (32 MB together when fresh), and a hibernated computer with Chromium open keeps a checkpoint of about 335 MB | Measured here; checkpoint size from the [spikes](spikes.md), hibernate row |
| Tools | Go 1.27.5 or newer to build, and Flutter 3.50.2 for the web client. Docker with buildx to build the desktop image. jq and curl for this guide | |
| Network | Outbound HTTPS to the model provider. In ACME mode, inbound ports 80 and 443 | |

## Capacity

How many computers one host runs at once depends on its memory: a hibernated computer takes only disk, and the idle timeout hibernates each computer nobody uses. Plan with the PSS of a running computer, which counts each page that computers share, such as the image's layers in the page cache, once across them:

| Backend | RSS per computer | PSS per computer | Running computers per 16 GiB, 2 GiB kept for the host |
|---|---|---|---|
| kvm | 624-626 MiB | 447-449 MiB | about 32 |
| systrap | 1103-1115 MiB | 417-424 MiB | about 33 |

The last column is (16 GiB - 2 GiB) / PSS. It holds for desktops that sit at a blank page; a computer whose bot browses grows with its pages, up to its 6 GiB cap, so a host that must never refuse a wake needs 6 GiB for each computer that runs at once.

Method, on 2026-12-10, on the reference host (Intel Xeon Gold 6138, 80 threads, 754 GiB, kernel 7.0.0-44) with gvx main 04efe8f: `TestCapacity_memoryPerComputer` in [`internal/out/gvx/e2e_capacity_test.go`](../internal/out/gvx/e2e_capacity_test.go) boots four computers at once on one host, opens Chromium on `about:blank` in each and waits until its DevTools answer, lets them sit for 30 s, then reads `Computer.Memory` of each: the RSS and PSS of the worker process and every process under it, each address space counted once. Run it with:

```sh
DALBANG_E2E=1 DALBANG_IMAGE=dalbang-desktop.oci.tar DALBANG_PLATFORM=kvm \
  go test -run TestCapacity_memoryPerComputer -v ./internal/out/gvx/
```

`DALBANG_CAPACITY_N` sets how many computers it boots. Unverified: these figures on linux/arm64 and on macOS (hvf), which need that hardware.

## Install

There is no release binary yet, and the desktop image is not published. Build both from source.

```sh
git clone https://github.com/gosuda/dalbang.git
cd dalbang
go build -o bin/dalbang ./cmd/dalbang
```

That binary answers `/` with a page saying the web client is missing. To serve the Flutter web client from the binary, build it first with Flutter 3.50.2, then build the binary with the `release` tag; the web build took about 2 minutes on the reference host:

```sh
scripts/build-web.sh
go build -tags release -o bin/dalbang ./cmd/dalbang
```

## The desktop image

Without a desktop image, dalbang runs bots that fetch pages and search, and every `/v1/computer` route answers 503. To give each account a desktop, build the image as [`image/README.md`](../image/README.md) describes. That build loads `ghcr.io/gosuda/dalbang-desktop:2026.12.07` into Docker. gvx reads an OCI archive, which `docker save` writes:

```sh
docker save -o dalbang-desktop.oci.tar ghcr.io/gosuda/dalbang-desktop:2026.12.07
```

Once the image is published, `docker pull` of the same name replaces the build, and the same `docker save` writes the archive.

## Configure

Computers need the server's vault identity, an age post-quantum key that seals each account's vault and its computer's checkpoints. Make it with `age-keygen`, here run from the age module through Go; it writes the file with mode 0600:

```sh
go run filippo.io/age/cmd/age-keygen@v1.4.0 -o vault.key
```

dalbang reads `dalbang.toml` from its working directory. This one gives it one provider, read from the `XAI_API_KEY` environment variable, the desktop image, and the vault identity by its file, so the config holds no secret. The model's capabilities are the operator's to state; the values here are an example, not xAI's published limits:

```toml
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

[computers]
image = "dalbang-desktop.oci.tar"
platform = "kvm"

[vault]
identity_file = "vault.key"
```

Use `platform = "systrap"` on a host without KVM. To let every computer reach a NAS or an intranet, list its private ranges, for example `lan_allowlist = ["192.168.1.20/32"]` under `[computers]`, or `DALBANG_COMPUTERS_LAN_ALLOWLIST="192.168.1.20/32 192.168.1.30/32"`. Without it no computer reaches a private address. A team's network mode still decides on a listed address: `allowlist_only` also needs a team rule that matches it. The server refuses a list that holds a public range, loopback, link-local or shared address space, or any part of the guests' own network 10.0.2.0/24, and a list turns gvx's LAN isolation off, which [SECURITY.md](../SECURITY.md) explains. Relative `image` and `identity_file` paths are read from the working directory. Keep `vault.key` outside the data directory, and never lose it: without it no vault item and no checkpoint can be opened. A computer whose account key the current `vault.key` does not open still runs: it boots cold from its volumes, hibernates without a checkpoint, and the log says so for its account. `vault.identity_env` can name an environment variable that holds the key instead of a file. The data goes to `./data`, and the API listens on `127.0.0.1:8080`. On Linux, keep the absolute path of the data directory within 68 bytes: each running computer has a control socket in `computers/run` under it, and a socket path may hold at most 100 bytes. On macOS the control sockets live in the user-private temporary directory instead, so the data directory may be longer. On macOS a computer's A and AAAA lookups use the operating system's resolver, including scoped and VPN DNS; queries for other record types still use the flat servers of `/etc/resolv.conf`. [Configuration](../README.md#configuration) in the README lists every key and its environment variable.

## Start and claim

Start the server with the key in its environment, and keep its log:

```sh
export XAI_API_KEY=...
bin/dalbang serve 2>>dalbang.log
```

The log is JSON lines. On an unclaimed instance, each start logs a new setup token, and only the latest one works:

```json
{"time":"2026-12-09T05:32:22.153904593+09:00","level":"INFO","msg":"this instance is unclaimed: claim it with POST /v1/setup, sending this setup token with the first admin's email, name and password","setup_token":"..."}
```

In a second shell in the same directory, claim the instance with that token. The password needs at least 15 characters. The answer is the first admin's session, and this keeps its access token:

```sh
TOKEN=$(jq -rR 'fromjson? | .setup_token // empty' dalbang.log | tail -n 1)
ACCESS=$(jq -n --arg token "$TOKEN" \
    '{token: $token, email: "admin@example.com", name: "Admin", password: "correct horse battery staple"}' |
  curl -sS http://127.0.0.1:8080/v1/setup -H 'Content-Type: application/json' -d @- | jq -r .access_token)
```

A second claim answers `{"code":"setup_claimed","message":"this instance is already set up",...}`. The web client's sign-in screen can claim the instance too.

Check the desktop. The first wake builds the layer cache from the image, which took 31 to 35 s on kvm and 34 s on systrap; a wake from hibernation took under 0.5 s:

```sh
curl -sS -X POST http://127.0.0.1:8080/v1/computer/wake -H "Authorization: Bearer $ACCESS"
```

```json
{"state":"ready","since":"2026-12-08T20:32:57.909708751Z"}
```

## Invites

Sign-up is closed. An admin invites each person, as a `member` or an `admin`, and may bind the invite to one email address:

```sh
curl -sS http://127.0.0.1:8080/v1/invites -H "Authorization: Bearer $ACCESS" \
  -H 'Content-Type: application/json' -d '{"role": "member", "email": "ana@example.com"}'
```

```json
{"id":"BOFPH6I6LIWPPBLRRJRZKTLFIU","code":"...","email":"ana@example.com","role":"member","expires_at":"2026-12-15T20:30:05.00536635Z","created_by":"UIAJTJMP525YIK6U4W2BPFDWTO"}
```

The invite lasts 7 days. Give the person the `code`; they accept it on the web client's sign-in screen, or with `POST /v1/invites/accept`, which takes `code`, `email`, `name` and `password` and answers with their session.

Name the address when the person should get notification email at once. The server mails only a confirmed address: the first admin's, and the one an invite names, which whoever accepts must type. An account made from an invite without an email chooses its own address, which nothing confirms, so its notifications end at Web Push until its holder confirms the address in Settings: that mails the address a link, which works once and for an hour and needs the mail relay and `listen.public_origin`.

## Voice

Voice needs a speech endpoint: any API that serves OpenAI's audio routes, `/audio/transcriptions` and `/audio/speech`, or xAI's, `/stt` and `/tts`. It can be OpenAI, xAI, or a server on this host, so a deployment whose bots run on Anthropic gets voice too. Without `speech.base_url`, the server takes no voice, and `GET /v1/server/status` reports `"voice": "unavailable"`. dalbang asks the endpoint for 16-bit PCM at 24 kHz both ways.

OpenAI's routes, which most local servers serve as well, need a transcription model, a speech model and a voice:

```toml
[speech]
base_url = "https://api.openai.com/v1"
api_key_env = "OPENAI_API_KEY"
transcription_model = "gpt-4o-transcribe"
speech_model = "gpt-4o-mini-tts"
voice = "alloy"
```

xAI's routes take `dialect = "xai"`. Its defaults serve without a transcription model or a voice, and its speech route takes no model, so `speech_model` is refused:

```toml
[speech]
base_url = "https://api.x.ai/v1"
dialect = "xai"
api_key_env = "XAI_API_KEY"
voice = "eve"
```

A local server may need no key: leave out `api_key` and `api_key_env`. The base URL includes `/v1` and may be plain HTTP. The speech endpoint hears every dictation and voice memo and speaks every reply, so point it only at a server you trust with them.

A realtime conversation is opt-in. It needs the speech endpoint and a realtime model of xAI or OpenAI, paid for with that provider's `api_key` and reached through its `base_url`. The provider's key needs no models of its own for this:

```toml
[speech]
# the endpoint settings above, then:
realtime_model = "xai/grok-voice-3.0"
realtime_voice = "eve"

[providers.xai]
api_key_env = "XAI_API_KEY"
```

OpenAI's realtime models transcribe what the person says only when they are given a transcription model, so `openai/gpt-realtime-2.1` also needs `realtime_transcription_model`, such as `"gpt-4o-transcribe"`. xAI's transcribe without one; `realtime_transcription_model = "grok-transcribe"` adds live updates as the person speaks. `GET /v1/server/status` reports `"realtime": "available"` once the model is set.

These settings were checked against fakes of each provider's wire and against the config tests only. No call has reached a live speech endpoint or realtime model yet.

## TLS

The server speaks plain HTTP only on loopback. It refuses any other address before it opens its data:

```text
dalbang serve: listen.addr (DALBANG_LISTEN_ADDR): "0.0.0.0:8080" resolves to 0.0.0.0: plain HTTP listens on loopback addresses only; use 127.0.0.1:8080 or localhost:8080, and to serve other hosts set listen.mode (DALBANG_LISTEN_MODE) to "proxy" behind a TLS reverse proxy on this host, or to "acme" for HTTPS with certificates from Let's Encrypt
```

To serve other hosts, pick one mode, and set `public_origin` to the origin browsers use: the live screen and the bot events refuse pages from any other origin.

**Reverse proxy.** dalbang serves plain HTTP on loopback or on a Unix socket, and a proxy on the same host terminates TLS:

```toml
[listen]
mode = "proxy"
addr = "/run/dalbang/dalbang.sock"
public_origin = "https://dalbang.example.com"
trusted_proxies = ["127.0.0.1/32"]
```

`trusted_proxies` lists the proxy, which a Unix socket counts as `127.0.0.1`, so the server counts each sign-in start against the client address the proxy adds to `X-Forwarded-For` (nginx: `proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;`) rather than against the proxy's own, which would give every client one limit of 60 starts. The server creates the socket, so its directory must exist and be writable by the server's user. The proxy must forward every path to `addr`, pass WebSocket upgrades through (`/v1/computer/screen` and `/v1/bots/{id}/events` use them), and keep the browser's `Origin` header. To reach the socket, the proxy's user needs write permission on it. The socket takes its mode from the server's umask, so a proxy in the server's group needs a umask such as `0007`. On the reference host, the server answered on the socket:

```sh
curl -sS --unix-socket /run/dalbang/dalbang.sock http://dalbang/v1/version
```

**ACME.** dalbang gets and renews certificates from Let's Encrypt itself. The host names must resolve to this host, and ports 80 (HTTP-01 challenges and the redirect to HTTPS) and 443 must be reachable from the internet:

```toml
[listen]
mode = "acme"
acme_hosts = ["dalbang.example.com"]
public_origin = "https://dalbang.example.com"
```

Binding ports below 1024 needs root or the `CAP_NET_BIND_SERVICE` capability. Without it the start fails with `listen.acme_http_addr (DALBANG_LISTEN_ACME_HTTP_ADDR): listen tcp :80: bind: permission denied`. On the reference host, acme mode started on loopback test ports and redirected HTTP to HTTPS. No certificate was issued, since that host has no public name.

## Channels

Bots answer messages from Slack, Microsoft Teams, a mailbox of their own, and posts on X that mention the deployment's account. Each person connects their bots in the app's channel settings, with tokens, secrets and passwords saved as items of their own vault, so the server needs the vault identity for every channel. Every reply waits as a draft on a card for its person's allow. [docs/api.md](api.md#channels) describes each kind.

- **Slack** needs nothing of the operator. Each bot uses a Slack app of its own in Socket Mode, which connects out to Slack, so the server needs no public address for it.
- **Microsoft Teams** needs `listen.public_origin` to be a public HTTPS origin. Each bot's Bot Framework registration posts its activities to `https://<public origin>/v1/channels/<channel id>/teams/activities`, and Bot Framework posts only to HTTPS.
- **Mailboxes** need nothing of the operator. The server reads each one over IMAP and sends over SMTP, both with implicit TLS, at public addresses only.
- **X** needs the deployment's own X account and X app, which are the operator's, as the provider keys are. Without `x.account_id` the server reads no X and the link routes answer 503. With it, the server needs the vault identity and `listen.public_origin`, where X sends a person back after they link their account. Register `https://<public origin>/v1/x/oauth/callback` as the app's callback URL. The config names the environment variables of the three secrets and never holds them:

```toml
[x]
account_id = "1234567890"
client_id = "..."
client_secret_env = "X_CLIENT_SECRET"
bearer_token_env = "X_BEARER_TOKEN"
refresh_token_env = "X_REFRESH_TOKEN"
```

`account_id` is the X user ID of the deployment's account, and `client_id` the app's OAuth 2.0 client ID. The bearer token is the app's, which reads the account's mentions. The refresh token is that of the account's own OAuth 2.0 sign-in to the app, with the `tweet.read`, `tweet.write`, `users.read` and `offline.access` scopes, which posts the replies. X replaces the refresh token on every reply, so the server keeps the newest in `<data_dir>/x-refresh-token.age`, sealed to the vault identity, and uses the configured one only until that file exists. To sign the account in again, set the new refresh token and delete that file before the start. Each of the three secrets is at least 8 bytes, and so is each token X gives: the scrubber masks a secret so that an X that echoes it hands it to no model, and a mask on a shorter value would tell it. The server refuses to start on a shorter secret, on a token file that the vault identity does not open and on one that holds fewer than 8 bytes, and a reply or a link that gets a shorter token from X fails. The server reads the mentions once a minute, after the newest it read; X bills each read.

Each of these is an `[x]` key with its `DALBANG_X_` environment variable, as the other keys have.

## Notifications

Each thing a bot asks a person to notice, such as a card waiting for Allow or Deny, notifies the person's connected apps at once. When nobody acknowledges it, the server sends it on: by Web Push one minute after, and by email ten minutes after for the kinds that wait on a person, to a confirmed address. [Attention](api.md#attention) in the API lists the kinds and their rungs. A server without one of the two channels skips that rung. An account whose address is unconfirmed has no email rung: its notifications end at Web Push until its holder confirms the address ([Email confirmation](api.md#email-confirmation)).

**Web Push** is on when `listen.public_origin` is an `https` origin, as with a reverse proxy or acme mode, since browsers offer Web Push only to secure origins. There is nothing else to set: on its first start the server makes its VAPID key, keeps it in the database, and names it to browsers. Keep the key with the database: a new one would orphan every subscription. The server reaches push services at public addresses only, outbound on port 443.

**Email** needs an SMTP submission relay. The relay's password comes from the environment variable `password_env` names:

```toml
[mail]
host = "smtp.example.com"
tls = "starttls"
username = "dalbang@example.com"
password_env = "DALBANG_SMTP_PASSWORD"
from = "dalbang@example.com"
```

`from` is one address, bare or with a display name such as `"dalbang <dalbang@example.com>"`; the server refuses to start with anything else, and sends the bare address to the relay as the sender. `tls = "implicit"`, the default, opens TLS on port 465 before any SMTP; `starttls` upgrades on port 587 and refuses a relay that does not offer STARTTLS. The server verifies the relay's certificate against the host's roots and signs in only over TLS. Each email goes to the account's own address, carries the notification's words with the account's vault values masked, and links to the bot's chat at `public_origin`. A server that upgrades from a version that mailed every account mails an existing account only if its event log shows that the setup claim or an invite named its address; the upgrade makes that mark from the log, after the backup it takes first (see [Upgrades](#upgrades)). The same relay mails the one email an unconfirmed address gets, the link that confirms it: its words are the server's own, and at most 3 links wait for one account and for one address. A relay that answers 4xx or cannot be reached loses that one email; the log says so, without quoting the relay.

`GET /v1/server/status` answers `"push"` as `available` or `unavailable`, and `"email"` as `available`, `unconfirmed` or `unavailable`, so a client can say which rungs this server has. `"email"` is `available` only to an account the server mails, and `unconfirmed` to one it would mail once its holder confirmed the address, which takes the relay and `public_origin`.

## Upgrades

Stop the server (SIGINT or SIGTERM: it hibernates the running computers, waiting up to a minute), replace the binary, and start it. When the new binary has migration steps the database lacks, it first copies the database next to itself, then applies the steps in one transaction:

```json
{"time":"2026-12-09T05:31:06.193188687+09:00","level":"INFO","msg":"backed up the database before migrating it","backup":"data/dalbang.db.20261208T203106Z.before-rebuild-approvals-for-rules-and-review.bak","next_step":"rebuild-approvals-for-rules-and-review"}
```

Migrations only go forward. An older binary refuses a database that a newer one migrated:

```text
dalbang serve: migrate data/dalbang.db: the database records migration step "create-vault", which this dalbang does not have: the binary is older than the database. Run the dalbang release that migrated it or a newer one, or restore the backup taken before that step
```

To go back, stop the new server, copy the backup over `data/dalbang.db`, and start the old binary. This loses everything written to the database since the upgrade. A computer woken since then no longer has the checkpoint that the backup names, so it boots cold from its volumes: its files stay, and its open windows are gone. On the reference host, a computer hibernated by the old binary, woken and stopped under the new one, then woken by the old one again answered `"detail":"cold_boot_fallback"`. The database runs in WAL mode, and a clean stop leaves no `dalbang.db-wal` or `dalbang.db-shm` beside it; after a crash, delete those two files before you restore.

## Backups

Back up while the server is stopped, so the database is whole and every computer is hibernated. The data directory holds the database with its password hashes and the sealed vault, the computers' volumes, their checkpoints, sealed with keys that `vault.key` wraps, and the ACME account key. The volumes are not encrypted, so keep the archive as private as the directory, which dalbang creates with mode 0700. The layer cache can be rebuilt from the image, so leave it out:

```sh
tar -cf dalbang-backup.tar --exclude=data/computers/layers data
```

Keep `dalbang.toml` and the image archive with the backup: they live outside `data`, and a restore was tested only with the same image archive. Back up `vault.key` on its own, as carefully as the data: anyone who holds both can open every vault, and the data without the key opens no vault and no checkpoint. To restore, stop the server, move `data` aside, unpack the archive in its place and start. A restore to another path works too. On the reference host, with the same config, `vault.key` and image archive, an account restored from such an archive signed in, and its computer woke from its checkpoint after the first wake rebuilt the layer cache (35 s).

## Troubleshooting

| Symptom | Cause | Fix |
|---|---|---|
| `listen.addr (DALBANG_LISTEN_ADDR): listen tcp 127.0.0.1:8080: bind: address already in use` | Another process holds the port | Set `listen.addr` to a free loopback port |
| `... names no host, so it would listen on every interface` or `... plain HTTP listens on loopback addresses only` | A plain HTTP address off loopback | Use a loopback address, or proxy or acme mode ([TLS](#tls)) |
| `listen.acme_http_addr (...): listen tcp :80: bind: permission denied` | Ports below 1024 need a capability | Run with `CAP_NET_BIND_SERVICE`, or move the ports |
| `providers.xai.api_key_env names XAI_API_KEY, which is not set` | The key is missing from the server's environment | Export it before `serve` |
| `computers: gvx: image: stat dalbang-desktop.oci.tar: no such file or directory` | `computers.image` names no file; a relative path is read from the working directory | Fix the path, or write the archive ([The desktop image](#the-desktop-image)) |
| `computers: gvx: invalid computer config: platform "hvf", want "kvm" or "systrap"` | A backend the host operating system does not support | On Linux set `computers.platform` to `kvm` or `systrap`; on macOS on Apple silicon the default is `hvf` |
| `computers.lan_allowlist (DALBANG_COMPUTERS_LAN_ALLOWLIST): 8.8.8.0/24 is not inside the private ranges 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16 and fc00::/7` | A listed range is public, loopback, link-local or shared address space | List ranges inside the private ranges |
| `computers.lan_allowlist (DALBANG_COMPUTERS_LAN_ALLOWLIST): 10.0.0.0/8 overlaps the guest's own network 10.0.2.0/24; list the ranges of the LAN beside it` | A listed range holds the guests' NAT network | List the LAN's ranges that stop short of 10.0.2.0/24, such as `10.0.3.0/24` |
| `computers.lan_allowlist (DALBANG_COMPUTERS_LAN_ALLOWLIST) is set but computers.image (DALBANG_COMPUTERS_IMAGE) is not; set the image to run computers` | A LAN list without computers | Add the image, or drop the list |
| `computers: gvx: invalid computer config: control socket path has 102 bytes, limit 100` on Linux | The absolute path of the data directory is longer than 68 bytes | Move `data_dir` to a shorter path |
| `/v1/computer` answers 503 `unavailable` | No `computers.image` in the config | Add the image |
| Clients say "The server's disk is nearly full" | The disk that holds `data_dir` has less than 10 GiB, or less than a tenth of its size, free to the server's user | Free space on that disk, or move `data_dir` to a larger one |
| `computers need the vault identity, which seals their checkpoints: set vault.identity_file ...` | `computers.image` is set without a vault identity | Make `vault.key` and set `identity_file` ([Configure](#configure)) |
| `vault.identity_file (DALBANG_VAULT_IDENTITY_FILE) names vault.key, which cannot be read: open vault.key: no such file or directory` | The key file is missing, or not at that path from the working directory | Restore the key from its backup, or fix the path |
| A computer goes to `failed` on its first wake on kvm (not reproduced here) | The server's user cannot open `/dev/kvm` | Grant that user access to `/dev/kvm` (the `kvm` group), or use `systrap` |
| `hvf: hv_vm_create failed: HV_UNSUPPORTED` on macOS | The host exposes no Hypervisor.framework virtual machines, as a macOS guest virtual machine does | Run the server on Apple silicon hardware, not inside a macOS virtual machine |
| On systrap in Docker or Kubernetes: `initialize systrap: wait failed: ptrace status unexpected: got 139, wanted stopped (subprocess died)` or `unable to attach: operation not permitted` (gvx's [troubleshooting guide](https://github.com/gfire-sigs/gvx/blob/main/docs/troubleshooting.md#21-running-rungvx-in-a-linux-container); not reproduced here) | A stacked AppArmor profile, such as `docker-default//&unconfined` on kernels with `kernel.apparmor_restrict_unprivileged_unconfined=1`, denies signals or `ptrace` inside the container, or `kernel.yama.ptrace_scope` is 2 or higher | Upgrade Docker, or containerd to a release with containerd/containerd#14487; keep `ptrace_scope` at 0 or 1; or, where neither is possible, run the container with AppArmor `Unconfined`. No capability, device or privileged mode is needed |
| `the database records migration step "...", which this dalbang does not have` | The binary is older than the database | Run the newer binary, or restore the backup ([Upgrades](#upgrades)) |
| The live screen or bot events answer a browser with 403 `forbidden` | The page's origin is not `listen.public_origin` | Set `public_origin` to the origin in the browser's address bar |
