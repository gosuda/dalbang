# AGENTS.md

Instructions for coding agents working in dalbang. Read [CONTRIBUTE.md](CONTRIBUTE.md) and [REVIEW.md](REVIEW.md) before the first change: they are this repository's rules, and every change is reviewed against them.

## Deviations from go-ultimate

Follow the go-ultimate skill except where this list says otherwise. Both deviations are the owner's decisions.

- gglint and sloplint replace golangci-lint. Their configs are `gglint.toml` and `sloplint.toml`. Do not add a `.golangci.yml`.
- The client is Flutter (Dart), not Go.

## Gates

- `scripts/gates.sh` is the gate command of the Go code, and it must pass before every commit. `scripts/client-gates.sh` must pass for a change to `app/`, `internal/in/web/`, `scripts/build-web.sh`, `scripts/check-macos-client.sh` or `scripts/client-gates.sh`; the hook runs it when the staged change touches one of them, so such a commit needs Flutter 3.50.2 and Chrome, which runs the web platform's tests. On a fresh checkout, run `scripts/gates.sh tools` once: it installs the pinned sloplint, then runs the gates.
- The gates need network access. Go modules and the sloplint release are fetched once, and govulncheck fetches the Go vulnerability database on every run.
- Turn on the hook with `git config core.hooksPath .githooks`. The hook runs the gates on the whole working tree, not on the staged change. An unstaged edit or an untracked file can fail an unrelated commit, or let a broken staged change pass. Commit from a worktree that holds only the change being committed.
- Fix each finding in the code. A `//nolint`, `sloplint-allow`, `[[exclude]]`, baseline or mode change needs the approval that REVIEW.md describes.
- CI runs as GitHub Actions workflows on Depot runners. `.github/workflows/pr.yml` runs these gates on every pull request, and the client gates when the client changed. `.github/workflows/image.yml` builds the desktop image when `image/` changes. `.github/workflows/e2e.yml` runs the end-to-end tests on `main`, every night and on demand, on gvx's kvm backend when the runner has a usable `/dev/kvm` and on systrap when it has not.

## Dependencies and workflows

- `go.mod` never carries a `replace` that points at a local checkout.
- Pin each Go tool with `go get -tool` and run it through `go tool`.
- gglint is pinned to the release v0.1.4, never to unreleased commits.
- In `.github/workflows`, pin every action by its full commit SHA with the version in a comment. Give each job only the permissions it uses.
- Jobs run on Depot runners: `depot-ubuntu-24.04` for amd64 and `depot-ubuntu-24.04-arm` for arm64, with `-4` or `-8` after the architecture for more vCPUs. Depot's runner types page lists the labels. A pull request from a fork runs on the matching GitHub-hosted label (`ubuntu-24.04`, `ubuntu-24.04-arm`) instead, and so does the job that holds the publish credential. Keep both rules when you add a job. The end-to-end job in `e2e.yml` runs on `ubuntu-24.04` too, because Depot's kernel lacks the `kcmp(2)` that `TestWave0` needs to count each address space of the worker once. A fork can edit them in its own pull request, so they choose where an unedited run goes and are no boundary; the settings in SECURITY.md's "CI on Depot runners" are.
- Depot presets `GOCACHEPROG` to a Go build cache that every branch shares. A step that runs `go` unsets it, sets `GOENV=off`, and fails unless `go env GOCACHEPROG` is empty. setup-go sets `cache: false`, and a job restores no cache that another branch wrote. A cache key that you add holds the ref, the operating system, the architecture, the Go version and the job.

## Publication boundary

The owner set these rules on 2026-12-08 (human supplied).

- Pushing a feature branch and opening or updating its pull request on gosuda/dalbang needs no further go-ahead. The default branch changes only through merged pull requests; never push to it.
- Each act below still needs the owner's explicit go-ahead for that act:
  - merging a pull request;
  - creating a tag or a release;
  - setting up the gosuda.org import path;
  - publishing the desktop image to ghcr.io, and running a push relay.
- The image workflow publishes only on a manual dispatch from `main`, through the `publish` environment. [SECURITY.md](SECURITY.md) lists the GitHub settings that this gate depends on.

## gvx

dalbang dogfoods gvx (human supplied, 2026-12-08). A gvx defect, limitation or slow path found while working on dalbang is fixed upstream, never worked around silently:

- File the issue and the pull request on https://github.com/gfire-sigs/gvx directly, following gvx's AGENTS.md, including the independent review it requires.
- A workaround in dalbang names that gvx issue or pull request where it lives. Delete the workaround when a gvx release with the fix is pinned.
- Measure gvx performance work on dalbang's own workload: boot, checkpoint, restore and screen latency, as `docs/spikes.md` records them.
