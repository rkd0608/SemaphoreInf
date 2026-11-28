# Plan 24 A1 + B1: session-setup and recycle instrumentation (local) — 2026-11-27

Local only: no cloud, no paid run, nothing deployed. Committed as `b35dc1f`. This is the measurement
groundwork for [plan 24](../plan/24-session-path-and-recycle.md). The next paid run is what
turns it into numbers.

## What was built

**Gateway: per-stage session setup (A1).** `pkg/gateway/session_setup.go`. Every admitted
session (WebSocket and HTTP stream) is timed in seven fixed stages:

| Stage | Meaning |
| --- | --- |
| `admission` | request reached the gateway → the authority admitted it |
| `fence` | the `BeginUpstream` directory fence before the dial |
| `connect` | TCP connect to the app or worker ingress (`httptrace`; absent when reused) |
| `tls` | TLS handshake on that connection (absent when reused or plaintext) |
| `ingress_check` | the worker ingress's own serving-replica check, as it reports it |
| `upstream` | upstream request written → first response byte |
| `total` | request reached the gateway → upstream answered |

- Always on, in Prometheus: `semaphore_gateway_session_setup_seconds{transport,stage}` (buckets
  from 0.5 ms) and `semaphore_gateway_upstream_connections_total{transport,connection=new|reused}`.
  The bench collector already scrapes gateway histograms, so the next run reports them with
  no staging change.
- Opt-in per session: `durable-gateway --server-timing` answers with a W3C `Server-Timing`
  header, names namespaced `sema-*`. Off by default because it exposes internal hop timings.
  An app's own `Server-Timing` entries are kept. Any app entries in the `sema-` namespace are
  dropped, the same rule as `X-Semaphore-*` headers.

**Worker ingress (A1).** `pkg/ingress/worker.go` reports how long its serving check took in
`X-Semaphore-Ingress-Check-Us`. The app's own value is removed first. The gateway reads it
only on worker-ingress routes and never forwards it.

**Load client (A1).** `pkg/loadtest` records each session's gateway stages as
`server_setup_ms`, keeping only known `sema-*` stage names. It summarizes one distribution
per stage. `sessionclient.DialWebSocketHeader` returns the upgrade's headers.

**Recycle steps (B1).** `GET /v1/worker-enrollment/{allocation}/starts` (operator only) returns
every start still in the replicas' timelines, with each recycle's steps:
- stop
- baseline
- replacement
- application startup
- the gateway path probe

It also returns `ready_seconds` and `admittable_seconds`. The status endpoint keeps its own
limit of 4 starts. Staging's `operator.sh call` already allows this path.

**Collector.** `infra/localstack/benchmark.py`:
- `server_setup_ms` per stage, written to bench-echo, bench-llm and recycle-lane `benchmark.json`;
- `recycle_steps_s` per step, plus ready and admittable seconds, for the recycles inside the
  measured window.

The raw starts are kept as `replica-starts.json`. If the step read fails, the error goes into
the summary as `recycle_steps_error` and the lane still completes.

## Findings while building (from code, not yet measured)

- **Zero baseline tolerance.** No replica sets `BaselineToleranceMiB`, so it is 0 MiB.
  `pkg/agent/baseline_residue_test.go` shows that 2 MiB of driver residue makes a recycle wait
  the whole `BaselineWaitS` and then fail. With a tolerance above the residue, the same recycle
  completes immediately.
- **The gateway path probe sets a floor on recycle.** A recycled replica becomes admittable
  only after the gateway's path probe passes. The probe runs on the gateway tick, which is
  TTL/4 = 2.5 s with the default 10 s lease (`pkg/directory/appdir/gateway.go` Run). That adds
  up to ~2.5 s per recycle. It is a likely part of the 8 s echo recycle; the `starts` export
  will show it as the `gateway_path_probe` step.

## Gates (exit codes)

| Gate | Result |
| --- | --- |
| `go build ./pkg/... ./cmd/...`, `go vet` (touched packages), `gofmt -l` | 0, clean |
| `go test -race` gateway, ingress, loadtest, sessionclient, appapi, cmd/sema-app | 0 |
| `go test -race` pkg/agent | 1: only `TestICEPublicationArguments` fails, and it predates these changes. Its echo source/spec drift check compares `apps/echo/server.py` with `apps/examples/echo.json`; neither file has changed since HEAD `c87ee80`, and the failure is unrelated to this work. New `TestZeroTolerance…` passes. |
| Pg: `TestPgPreparedWorkerStartsReturnsEveryRecycleWithItsSteps` (+ timeline/replace tests), loopback PostgreSQL 17 via `local_job.sh` | 0, verbose run confirms it ran (not skipped); cleanup confirmed, jobs settled |
| `pytest infra/localstack/tests` | 210 passed |
| `golangci-lint` (touched packages) | 6 issues, all in files this change does not touch (they predate it); every changed file is clean |
| Secrets scan of the diff | none |

**Review** (code-reviewer agent; no critical or high findings). Fixed before the commit:
- a reroute reported the failed attempt's connect and TLS times (now reset per attempt);
- one unreadable allocation failed the whole recycle-step read, and a short read wasn't flagged;
- the Server-Timing filter split a quoted `desc` and rewrote values it didn't need to touch;
- short fractional seconds weren't padded when parsing Go timestamps.

**One intermittent failure.** `pkg/gateway` failed once while it ran alongside `cmd/sema-app`'s
heavy tests. The failing test wasn't captured. Six full-package reruns passed, and the new
setup tests passed 40 times in a row.

Not covered locally:
- a gateway → real worker ingress → app path in one test (the stages are tested on each side);
- the local echo recycle on Docker (B1). Running a local-stack workload needs the operator to
  type the Auth0 secret at a masked prompt.

## Still to do for the next paid run (needs a reviewer pass and a delta list first)

- Add `--server-timing` to the bench gateway (`infra/staging/service-bootstrap.sh`, gateway
  role) in a newly frozen campaign. Without it the run still gets the Prometheus stage
  distributions, but not the per-session split.
- Rebuild the load client and the platform binaries from these sources (new pins).
