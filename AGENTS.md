# AGENTS.md

Instructions for coding agents working in dalbang. Read [CONTRIBUTE.md](CONTRIBUTE.md) and [REVIEW.md](REVIEW.md) before the first change: they are this repository's rules, and every change is reviewed against them.

## Deviations from go-ultimate

Follow the go-ultimate skill except where this list says otherwise. Both deviations are the owner's decisions.

- gglint and sloplint replace golangci-lint. Their configs are `gglint.toml` and `sloplint.toml`. Do not add a `.golangci.yml`.
- The client is Flutter (Dart), not Go.

## Gates

- `scripts/gates.sh` is the gate command of the Go code, and it must pass before every commit. A change under `app/` must also pass `scripts/client-gates.sh`, which needs Flutter 3.50.2 and runs the client's analyzer, tests and web build. On a fresh checkout, run `scripts/gates.sh tools` once: it installs the pinned sloplint, then runs the gates.
- The gates need network access. Go modules and the sloplint release are fetched once, and govulncheck fetches the Go vulnerability database on every run.
- Turn on the hook with `git config core.hooksPath .githooks`. The hook runs the gates on the whole working tree, not on the staged change. An unstaged edit or an untracked file can fail an unrelated commit, or let a broken staged change pass. Commit from a worktree that holds only the change being committed.
- Fix each finding in the code. A `//nolint`, `sloplint-allow`, `[[exclude]]`, baseline or mode change needs the approval that REVIEW.md describes.

## Dependencies and workflows

- `go.mod` never carries a `replace` that points at a local checkout.
- Pin each Go tool with `go get -tool` and run it through `go tool`.
- gglint is pinned to the release v0.1.2, never to unreleased commits. v0.1.2 reports four false `checklinkname` findings in gvx's dependencies, so `gglint.toml` excludes exactly those four symbols. [gosuda/gglint#38](https://github.com/gosuda/gglint/pull/38) fixes them; once a release contains it, move the pin to that release and delete the exclusion.
- In `.github/workflows`, pin every action by its full commit SHA with the version in a comment. Give each job only the permissions it uses.

## Publication boundary

Work stays local and reversible. Each act below needs the owner's explicit go-ahead for that act. Approval of the design plan does not cover any of them.

- Creating the GitHub repository or the gosuda.org import path.
- Pushing, opening a pull request, or creating a tag.
- Publishing the desktop image to ghcr.io. The image workflow publishes only on a manual dispatch from `main`, through the `publish` environment. [SECURITY.md](SECURITY.md) lists the GitHub settings that this gate depends on.
- Running a push relay.
- Sending anything upstream, such as a gvx issue or patch.

The default branch changes only through pull requests.
