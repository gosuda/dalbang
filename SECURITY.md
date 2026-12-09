# Security policy

dalbang is pre-alpha. It has no release yet, and fixes land only on the default branch.

## Reporting a vulnerability

Report privately. Do not open a public issue or pull request about a vulnerability.

- Once the repository is public on GitHub, use its private vulnerability reporting: **Security**, then **Report a vulnerability**.
- Until then, the code is shared only by its maintainers, and no repository file names a contact. Send the report privately to the maintainer who shared the code with you.

Include the commit, a test or the steps that show the problem, and what an attacker gains.

## Trust boundaries

The design rests on the boundaries below. [REVIEW.md](REVIEW.md) makes four of them review rules: vault fills, approvals, the screen lease and untrusted content. The first two rows and the last are in the code so far. The rest describe parts that do not exist yet; the vault and approval boundaries will each land with a property test.

| Boundary | Rule | Status |
|---|---|---|
| Accounts and sessions | Sign-up is closed. A one-time setup token from the operator log claims the first admin account, and invites create every other account. Passwords are stored as argon2id hashes. Setup tokens, access and refresh tokens and invite codes carry at least 128 random bits and are stored only as SHA-256 hashes. A refresh token rotates on every use, and presenting one that was already rotated away revokes the whole session. The event log never holds a secret or token, raw or hashed. | In the code |
| Serving | The server listens only on loopback until TLS is configured, through built-in ACME or behind a reverse proxy. | In the code |
| Vault fills | A secret filled by reference never reaches provider traffic, WebSocket frames, events, transcripts, logs or checkpoints, in plaintext or any common encoding. A fill first checks the origin of the frame that holds the target field. | Design |
| Command variables | Variables injected into commands are for use, not for viewing. Every command that references one asks first, and its output is scrubbed. | Design |
| Approvals | No gated call runs without a grant whose hash matches the frozen call. Voice may deny or stop, never allow. | Design |
| Computer | Each user has at most one computer worker. The server holds the screen lease, and only the lease holder's input reaches the desktop over RFB. | Design |
| Untrusted content | Text from pages, email and files never counts as a user instruction. Reading it taints the turn, and a tainted turn runs no call that can reach the network, such as a shell command, a page load or input on the screen, without a person's allow. | In the code |

## Publishing the desktop image

[`.github/workflows/image.yml`](.github/workflows/image.yml) builds the image for every pull request and every push to `main` that changes `image/`. It publishes to `ghcr.io/gosuda/dalbang-desktop` only on a manual dispatch from `main`, in a job that runs in the `publish` environment and logs in with a credential that only that environment holds. No job writes packages with `GITHUB_TOKEN`.

That gate depends on GitHub settings that live outside this repository. The repository does not exist yet, so nobody has applied them. Apply them before the first dispatch, except the last row, whose page exists only once the first publish has created the package:

| Where | Setting |
|---|---|
| Repository: Actions, workflow permissions | `GITHUB_TOKEN` gets read-only access by default |
| Repository: branch rules for `main` | Changes arrive only through pull requests |
| Environment `publish` | Deployment branches: `main` only. Required reviewers: at least one maintainer |
| Environment `publish`: secret `GHCR_PUBLISH_TOKEN` | A classic personal access token with `write:packages`, the only kind of personal access token GitHub Packages accepts. That scope reaches every package its owner can write, so prefer a dedicated machine account whose only package write access is `dalbang-desktop`. The token is stored nowhere else |
| Environment `publish`: variable `GHCR_PUBLISH_USER` | The login of the account that owns that token |
| Organization `gosuda`: Packages, default package settings | "Inherit access from source repository" is off before the first publish, so the new package does not take the dalbang repository's access |
| Package `dalbang-desktop`: "Manage Actions access" | The dalbang repository is not listed |

The two package rows close the path that the others leave open. A workflow file can ask for `packages: write` itself, whatever the repository default, and a branch can carry an edited workflow. The image's `org.opencontainers.image.source` label links the package to the repository, and by default a linked package lets the repository's workflows write to it. With that access removed, `GITHUB_TOKEN` cannot write the package from any branch, and the only credential that can reaches a job on `main` after a reviewer approves it. If the organization keeps inheritance on for its other packages, turn it off for this package right after the first publish instead; until then, a workflow on any dalbang branch that asks for `packages: write` can push the image.

## Known residual risks

The Wave 0 spikes ran the computer worker and its desktop guest on gvx v0.35.10002026113000 under the kvm and systrap platforms, and [`docs/spikes.md`](docs/spikes.md) records the results; the raw receipts stay on the machine that ran the spikes. `TestWave0` passed again on both platforms on the pinned gvx main 04efe8f. Each risk below says where it comes from: a spike measurement, gvx's source, or this repository's code and design.

- **Command variables can leak.** This follows from the design and no spike measured it. A command that can read an injected variable can also print it in an encoding that the output scrubber misses, for example `printenv | xxd`. Asking first narrows this risk; it does not close it.
- **Guest TCP egress has no allowlist.** This comes from this repository's code and gvx's source at v0.37.10002026120701-0.20261209102650-04efe8fdb79d. The worker runs gvx's NAT with LAN isolation on and no stream interceptor. LAN isolation refuses TCP and UDP to the host gateway 10.0.2.2 and to the addresses that Go's `netip` calls private, link-local or multicast (`resolveOutboundTarget` in gvx's `pkg/netbackend/nat_forwarder.go`). The worker's NAT policy (`guestNetworkPolicy` in [`internal/out/gvx/worker.go`](internal/out/gvx/worker.go)) also refuses the shared address space 100.64.0.0/10, which holds carrier-grade NAT, Tailscale tailnets and Alibaba Cloud's metadata service, the benchmarking range 198.18.0.0/15, NAT64 (64:ff9b::/96 and 64:ff9b:1::/48) and 6to4 (2002::/16). The gateway check compares the destination with 10.0.2.2 alone, and the worker dials with the host's own network stack, so guest TCP to one of the host's public addresses reaches every host service that listens on a wildcard address such as 0.0.0.0. The same holds for a public address that the host's router forwards back to it. Bind host services that the guest must not reach to loopback. Every other address stays open to guest TCP, so a network that the host reaches through some other range, such as a VPN that routes public-looking addresses, is reachable from the guest. Names resolve through the host's resolvers, split DNS included, so a name can still lead the guest to such an address. Guest UDP stops there: the worker's UDP egress filter (`refuseUDPEgress` in [`internal/out/gvx/worker.go`](internal/out/gvx/worker.go)) drops every other guest UDP flow that would leave the sandbox, on a cold boot and after a restore. `TestHost_hibernateAndWake` checked this on kvm and systrap, on the cold boot and after the restore, before it began closing an outbound TCP connection ahead of its checkpoint; it now stops at that checkpoint (see the hibernate row of [`docs/spikes.md`](docs/spikes.md)), so only the cold-boot half still runs: from the guest, a DNS query over UDP to 1.1.1.1 gets no answer, while the same query to gvx's resolver at 10.0.2.3:53 does. Queries to that resolver bypass the filter by gvx's design and reach the host's resolvers, so a guest process can still carry data out in DNS names.
- **The guest X display is open to the desktop user.** Measured in the spikes; see the desktop boot row of `docs/spikes.md`. The boot gives `ubuntu` the X authority cookie, and in every spike run on both platforms a process running as `ubuntu` could use the display while one running as `nobody` could not. So every process that runs in the guest as `ubuntu` can read the screen and send input. The screen lease governs only input that arrives over RFB.
- **The VNC password is protected by file permissions alone.** Measured in the spikes; see the VNC password handling row of `docs/spikes.md`. The password reaches the guest only as `/root/.vnc/passwd` (root, 0600). In every spike run on both platforms since the password moved to that file, a command run as `ubuntu` read neither the file nor the password from its environment. Such a command holds no capabilities, and gvx ignores set-user-ID bits by default. A process running as root in the guest can read the file, which follows from its mode rather than from a spike, and with the password it can open an RFB session that bypasses the screen lease.
- **WebRTC is unavailable under gVisor.** Measured in the spikes; see the CDP + WebRTC row of `docs/spikes.md`. On both kvm and systrap, a WebRTC loopback test in Chromium gathered no ICE candidates and never opened its data channel, and Chromium logged `Could not bind NETLINK socket: Operation not supported (95)` (gvisor#17205). Meetings will therefore run captions-only.
- **Chromium runs without its own sandbox, with DevTools on guest loopback.** This is the boot wrapper in [`internal/out/gvx/boot/chromium`](internal/out/gvx/boot/chromium). It passes `--no-sandbox`, so only the gVisor guest contains a compromised renderer. It also opens the DevTools protocol, which has no authentication, on `127.0.0.1:9222`, where any guest process can drive the browser and its signed-in sessions.
- **A spray of failed sign-ins can lock everyone out of sign-in.** This follows from the sign-in limiter in [`internal/app/limiter.go`](internal/app/limiter.go) and was not measured end to end; the limiter's own test shows a fresh email refused after a spray. The limiter counts failures for at most 4096 emails and keeps each one while any of its failures is inside the 15-minute window, so a spray cannot wipe the count of an email under attack. While all 4096 slots are full, every email the limiter does not track shares one budget of 5 tries per 15 minutes, and sign-in asks the limiter before it checks the password. About 4101 failed sign-ins per 15 minutes therefore keep every untracked email refused with `rate_limited`, even with the right password. Sessions that already exist keep refreshing, an email the limiter tracks keeps its own 5 tries, and setup claims and invite acceptance do not go through the limiter.
