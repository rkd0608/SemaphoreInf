# OPS-04 slice 3: relay and worker metrics, usage drift and alert rules (local)

On 2026-11-15 the third OPS-04 slice ([ADR-066](../adr/0066-platform-metrics.md)) passed locally
on macOS (PostgreSQL 17.11, MinIO, Docker 29.5.3), on top of `28bd293` with slices 1 and 2
([gateway](local-gateway-metrics.md), [controller](local-controller-metrics.md)) uncommitted in
the tree. No cloud resource was used.

## What is built

### TURN relay ([metrics.go](../../pkg/turnrelay/metrics.go))

Relay-wide running totals that every session adds to alongside its own counters, so they
outlive a pruned session. Read at scrape time; no session ID is ever a label.
`turn-relay --metrics-listen` serves them.

| Metric | Labels |
|---|---|
| `semaphore_relay_sessions`, `semaphore_relay_ports_in_use`, `semaphore_relay_port_capacity` | none |
| `semaphore_relay_assigned_total`, `semaphore_relay_revoked_total` (confirmed closures, counted once) | none |
| `semaphore_relay_assign_failures_total` | `reason`: invalid_grant, closed, exists, no_ports, start_failed |
| `semaphore_relay_peer_bytes_total` | `direction`: to_worker, from_worker |
| `semaphore_relay_dropped_datagrams_total` | none |
| `semaphore_relay_first_worker_datagram_seconds` | none: assignment → first datagram from the worker (model-agnostic media start) |

### Worker agent ([agent_metrics.go](../../pkg/directory/appdir/agent_metrics.go))

On the durable `agent` role and `prepared-worker --metrics-listen`:

| Metric | Labels |
|---|---|
| `semaphore_agent_replica_starts_total` | `outcome`: ready, failed, transition_failed |
| `semaphore_agent_replica_start_failures_total` | `phase` (fixed startup phases, else `other`), `reason` (checkpoint_failed, process_exited, startup_timeout, startup_cancelled, phase_failed) |
| `semaphore_agent_recycles_total` | `outcome`: ready, failed |
| `semaphore_agent_lease_renew_failures_total`, `semaphore_agent_lease_lost_total` | none |

### Usage drift (controller, cluster-scoped)

Settlement writes a session's end and its usage row in one statement, so each gauge should
stay 0; a non-zero value is an accounting fault. Checked at most every 30 seconds, over
sessions ended in the last day and all open sessions.

- `semaphore_controller_unsettled_sessions`: connected sessions ended over a minute ago without
  a usage row.
- `semaphore_controller_usage_mismatched_sessions`: usage rows whose times or minutes disagree
  with their session by over a second.
- `semaphore_controller_orphaned_open_sessions`: open sessions pinned to a replica lost or
  removed over a minute ago.

### Gateway queue depth

`semaphore_gateway_admissions_in_progress`: session requests being admitted now, including
those waiting in the admission queue.

### Alert rules ([alerts.yml](../../infra/monitoring/alerts.yml))

Fifteen rules in four groups, with severity `page` or `ticket`:

- **Authority loss:** controller lease lost, agent lease lost, gateway `authority_lost` ends.
- **Stalled teardown:** oldest terminating over 15 minutes, cleanup pending, quarantined
  resources, uncertain allocations.
- **Failure spikes:** platform admission failures over 5%, setup failures, replica start and
  recycle failures, controller pass errors, unconfirmed releases, relay ports over 90%.
- **Settlement drift:** unsettled or mismatched usage, orphaned open sessions.

Thresholds are initial values to be tuned from the staging windows.
[`alerts_test.go`](../../pkg/metrics/alerts_test.go) loads the file strictly. It checks every
rule's fields, severity and `for` duration. It also checks that every metric an expression
names is one the gateway, controller, agent and relay register, and that each of the four
classes has a rule. `promtool` is not installed here, so PromQL syntax is not checked;
loading the rules into the staging metrics store (STAGE-01) is that check.

**Dependency:** `go.yaml.in/yaml/v3` v3.0.5, already in the module graph through the
Prometheus libraries, is now a direct requirement (test only). No new download.

## Evidence

| Check | Result |
|---|---|
| Relay: real TURN round trips counted both ways, first worker datagram timed once, `no_ports` and `invalid_grant` refusals, revoke counted once (idempotent second revoke), live gauges back to 0, totals intact after the closed session is pruned, no session ID in any metric | Pass; failed to compile first |
| `turn-relay --metrics-listen`: private address accepted, public refused | Pass |
| Agent: start outcomes and failure phase and reason with bounded labels; recycle outcomes; a renew failure then fencing counted once each | Pass; failed to compile first |
| `prepared-worker` refuses a public metrics address before contacting the control plane | Pass |
| PostgreSQL: the real agent in the gateway test reports one ready start and the recycle after the session | Pass (job `ops04s3-pg-1`) |
| PostgreSQL: drift gauges read 0 on a healthy ledger (settled session, never-connected admission), then 1 each for an unmetered session, a mismatched usage row and an open session on a lost replica | Pass (job `ops04s3-pg-1`) |
| Gateway: admissions in progress reads 1 while the authority holds an admission and 0 after | Pass; failed to compile first |
| Alert rules against registered metrics | Pass; failed first (no file) |
| Mutation: relay first datagram never timed | Caught |
| Mutation: in-progress gauge never decremented | Caught |
| Mutation: an alert naming a metric that does not exist | Caught |
| Mutation: recycle outcome never recorded (PostgreSQL) | Caught (`metrics missing ... recycles_total`, job `ops04s3-mut-2`) |
| Mutation: drift counting settled sessions (PostgreSQL) | Caught (`healthy ledger reports drift 1`, job `ops04s3-mut-3`) |
| `golangci-lint` on the touched packages | No finding in changed code |
| Full `go test -race ./...` with PostgreSQL, MinIO, Docker and the compiled agent (`SEMA_TEST_DOCKER=1`, `SEMA_TEST_APP_BINARY`) | Pass, 23 packages (job `ops04s3-full-race-1`, cleanup confirmed) |

## What OPS-04 still lacks, and why

OPS-04 stays unchecked. The rest of its list depends on other blueprint items:

| OPS-04 asks for | State |
|---|---|
| Reconnect and state-loss counts | Needs CORE-04 (resident reconnect): today a dropped client ends its session |
| GPU health | Needs CORE-02c GPU part: `prepared-worker` passes no GPUs or device sampler yet |
| Useful first output | The platform times first response and gaps without parsing protocols; "useful" needs the app's declared matcher (INTEL-01) |
| Request IDs on every API route | Organization and operator routes carry `X-Request-ID` tied to the audit log; tenant, agent and worker routes do not |
| Contained mode (`--container-receipt`) agent metrics | Not wired; the contained path is the earlier Modal route |
