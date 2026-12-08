# Reviewing dalbang

A finding names the defect, the consumer it hurts, the code path, the evidence quoted from the diff, and how bad it is in plain words. It also names the check that fails on it: a test, `scripts/gates.sh`, or a gglint or sloplint rule. A finding without a failing check is a question, not a finding.

## Trust boundaries

These rules come from the approved design plan (human supplied).

- **Vault values never leave by reference fills.** A secret filled through the vault must not reach provider requests, WebSocket frames, events, transcripts, logs or checkpoints, in plaintext or any common encoding. Block any change that adds a path out of the server without extending the leak test to that path.
- **Every gated effect needs its grant.** It runs only with an `approval.Grant` whose hash matches the frozen call. Reject a new tool, channel action or voice path that reaches an effect without that check. Voice may Deny or Stop, never Allow.
- **The server owns the screen lease.** Viewer input becomes RFB events only for the lease holder. A change that trusts the client to stay view-only is a defect.
- **Outside content stays untrusted.** Text from pages, email and files never counts as a user instruction.

## Shape

- `internal/app` holds the business decisions and imports no `net/http`, `os` or SDK packages. Adapters under `internal/in` and `internal/out` only talk to the outside, check shapes and convert formats. A decision inside an adapter is a finding.
- A protocol parser (RFB, CDP, provider streams) reports a malformed or unknown message as a typed error. It never skips bytes and carries on, because the stream would be out of step from then on.
- Flag dead code, commented-out code, TODO residue, debug logging and a second implementation of an existing behaviour.
- Flag a layer whose only job is to pass calls through.
- Flag a shim, alias or deprecated path kept beside its replacement. A change moves every caller.

## Gates

- `scripts/gates.sh` must pass: `go vet`, `go test -race`, govulncheck, gglint in strict mode and sloplint at standard strictness.
- A `//nolint`, `sloplint-allow`, `[[exclude]]`, mode change or baseline needs the user's explicit approval naming the rule and the invariant that makes the finding wrong. Without that, it is a finding.
- `go.mod` carries no `replace` pointing at a local checkout.
- A test earns its place by failing when the behaviour it guards breaks. Reject tests that pin incidental output or restate the implementation. The trust-boundary rules above are covered by property tests whose oracle does not reuse the code under test.
