# Contributing to dalbang

## Set up once

- Go 1.27.4 or newer, as `go.mod` says.
- On Linux, a C compiler, gcc or clang: `go test -race` needs cgo there. macOS needs none.
- On Linux, the GTK 3, X11 and Xi development packages (`libgtk-3-dev`, `libx11-dev` and `libxi-dev` on Debian and Ubuntu) for the client gates: the build hook of the desktop tray compiles against them when `flutter test` runs. Building the Linux app needs `libsecret-1-dev` too, which the session keeper links; the gates do not.
- `/usr/bin/python3`, 3.9 or newer: the Files tests run the guest program `internal/app/guestfiles.py` on the host, as the desktop image runs it.
- `git config core.hooksPath .githooks` turns on the pre-commit hook. It runs `scripts/gates.sh`.
- `scripts/gates.sh tools` downloads the pinned sloplint release into `.cache/tools` and checks its SHA-256. gglint runs through `go tool`.

## Make the change whole

- Change the contract, then move every caller in the same change. Leave no old path, shim, alias or deprecated route behind.
- Make the code read through its names, types and control flow. Comments say why, never what, and commented-out code does not ship.
- Name things for what they do. Opaque codes and numbered prefixes are rejected.
- Each test guards a behaviour a plausible fault would break, and fails without the code it covers.
- Nothing ships as a stub, placeholder or "later". Finish it, or leave it out.
- Add no plan, spec or design document unless the change was asked to carry one.

## Boundaries

These rules come from the workspace instructions (human supplied).

- Changes reach the default branch through pull requests only. Nobody pushes to it directly.
- Nobody publishes, deploys, creates tags or touches credentials as part of a change without the owner's explicit go-ahead for that act.
- Secrets never enter the repository. Tests generate their own throwaway keys at run time.
