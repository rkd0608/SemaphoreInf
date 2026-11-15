# OPS-04 slice 1: metrics foundation and gateway instrumentation (local)

On 2026-11-15 the first OPS-04 slice ([ADR-066](../adr/0066-platform-metrics.md)) passed
locally on macOS (PostgreSQL 17.11, MinIO, Docker 29.5.3) on top of `28bd293`. No cloud resource
was used.

## What is built

- **[`pkg/metrics`](../../pkg/metrics/metrics.go).** A per-process Prometheus registry with the Go
  runtime and process collectors; `GET /metrics` only (other methods 405, other paths 404); a
  listener that accepts only a loopback or private IP literal with a numeric port. Nothing
  touches the library's global registry.
- **`--metrics-listen` on the durable roles** ([cmd](../../cmd/sema-app/metrics.go)): API,
  controller, agent and durable gateway. The listener opens before the role starts, so a bad or
  busy address fails first; `migrate` refuses the flag. Off when empty.
- **Gateway instrumentation** ([`AppMetrics`](../../pkg/gateway/app_metrics.go)), on WebSocket
  sessions, WebRTC signaling attach and WebRTC create:

| Metric | Labels |
|---|---|
| `semaphore_gateway_admissions_total` | `transport`, `outcome` (admitted, unauthorized, forbidden, bad_request, not_found, queue_full, session_quota, capacity, unknown_app, paused, suspended, unsupported_protocol, wrong_transport, relay_unavailable, closed, timeout, unavailable) |
| `semaphore_gateway_admission_seconds` | `transport`, `result` (admitted, refused); includes queue wait |
| `semaphore_gateway_session_setup_failures_total` | `stage` (endpoint, ingress, authority, dial, accept, connected) |
| `semaphore_gateway_live_sessions` | none |
| `semaphore_gateway_sessions_ended_total` | `reason` (fixed end codes; anything else is `other`) |
| `semaphore_gateway_first_app_message_seconds` | none: connected → first app-to-client message |
| `semaphore_gateway_first_response_seconds` | none: first client message → next app message |
| `semaphore_gateway_max_app_gap_seconds` | none: per session, longest gap between app messages (trailing silence excluded) |
| `semaphore_gateway_session_duration_seconds` | none |
| `semaphore_gateway_release_unconfirmed_total` | none |

Timing reads message boundaries only, never payloads, so it works for any app. Whether a
message is useful output is not claimed (INTEL-01).

- **Dependency.** `github.com/prometheus/client_golang` v1.24.1 and its own dependencies only.
  v1.25.0 was tried first and refused: it raised the module to Go 1.26 and upgraded six
  existing `golang.org/x` and compression modules. The project's Go version and existing modules
  are unchanged.

## Evidence

| Check | Result |
|---|---|
| `pkg/metrics`: address rules (loopback, private v4 and v6 accepted; empty, wildcard, public, host name, missing or named port refused), exposition, 405/404, shutdown with context, registries independent of the global one | Pass; tests failed to compile first |
| Gateway: admission and session timings (two echoes 60 ms apart give one gap observation of at least 50 ms), refusals by safe code with the right HTTP status, unauthenticated request, dial failure as a setup stage, nothing left live, bounded labels, nil metrics | Pass; tests failed to compile first |
| Command: bad `--metrics-listen` refused before any directory access for gateway, controller and API; `migrate` refuses it; the server stops and the port closes | Pass; failed to compile first |
| PostgreSQL: real directory gateway, real echo worker, one session and one wrong key, metrics scraped over HTTP agree with the usage ledger (one row); the scrape contains no session ID, tenant, key or app name | Pass (jobs `ops04-pg-1`, `ops04-pg-2` with `-v`, cleanup confirmed) |
| Mutation: live sessions never decremented | Caught (`live sessions after release = 1`) |
| Mutation: app messages never timed | Caught (`first app message observations = 0`) |
| `golangci-lint` on the touched packages | No finding in new files (one ST1023 and one errcheck in the new tests fixed) |
| Full `go test -race ./...` with PostgreSQL, MinIO, Docker and the compiled agent (`SEMA_TEST_DOCKER=1`, `SEMA_TEST_APP_BINARY`) | Pass, 23 packages (job `ops04-full-race-1`, cleanup confirmed). Two test files received lint-only fixes during that run, so the gateway, metrics, command and appdir packages were run again on the final code: pass (job `ops04-pg-3`) |

## Not covered (later slices)

- Controller, allocation, startup and recycle metrics (slice 2).
- Relay, worker agent and GPU metrics, usage drift, correlation IDs in logs, and alert rules
  (slice 3). OPS-04 is checked only when all three slices pass.
- Metrics on `prepared-worker` and `turn-relay`, which have their own flag sets (slice 3).
- No hosted metrics store; that is STAGE-01.
