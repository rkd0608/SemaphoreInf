# Black-box app spec — local implementation, 2026-11-07

The user resumed engineering by requesting takeover of handover
`5466081ccdb31198a700ea64`. Writer ownership was acquired through the documented
manual-release claim route before project edits. Earlier stops on MiniCPM-o work
and new hardware runs remain in effect.

Implemented `pkg/appspec/appspec.go` under ADR-056 and plan 11 B1:

- Bounded `Parse` and `Load`, unknown-field and null refusal, named field errors.
- Pinned images, argument-array commands, route and health paths, startup bounds,
  CPU or GPU declarations, capacity, timeouts, recycle and scaling bounds.
- Defaults for route `/`, capacity `1` and `restart_after_session`; explicit invalid
  values do not receive defaults. Runtime-independent capacity/recycle helpers.
- Optional noncredential environment entries; credential-like keys and duplicate
  variable names refuse without echoing values.
- Qwen3-Omni example with the retained upstream image/model pins, upstream bundled
  duplex config, port 8000, `/v1/realtime` and two H100s. No model names occur in
  the parser implementation.

Verification: `go test -race ./...` and `go vet ./...` pass. The initial restricted
test run failed on existing loopback-listener tests, and vet was denied build-cache
access; both passed with the required local execution permissions. Focused checks
cover parser refusals, defaults, supported protocols, bounded reads, examples and
model neutrality. No container, engine or cloud job was launched; no spend or
qualification claim changed. The repository-wide whitespace check still reports
the pre-existing extra trailing blank line in `wave2-scope-control.md`.

B1's validator and Qwen spec are delivered. B1's CPU echo and other-stack examples
remain alongside their executable proof paths. Next is B2: run, serve, recycle and
reap a CPU echo app using an app spec. B3 gateway admission/proxying and B4 warm
pools/scaling remain unimplemented for this contract. B5 needs explicit user
go-ahead and a fresh campaign authorization; validating JSON is no hardware proof.
