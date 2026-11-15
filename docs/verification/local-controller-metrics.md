# OPS-04 slice 2: controller metrics (local)

On 2026-11-15 the second OPS-04 slice ([ADR-066](../adr/0066-platform-metrics.md)) passed
locally on macOS (PostgreSQL 17.11, MinIO, Docker 29.5.3), on top of `28bd293` with slice 1
([local-gateway-metrics.md](local-gateway-metrics.md)) uncommitted in the tree. No cloud
resource was used.

## What is built

[`ControllerMetrics`](../../pkg/directory/appdir/controller_metrics.go) joins the controller's
`--metrics-listen` registry. `RunScaler` feeds it every tick
([scaler.go](../../pkg/directory/appdir/scaler.go)). Every fleet figure is scoped to the
controller's own cluster, so two controllers never count the same allocation or replica.

| Metric | Source | Labels |
|---|---|---|
| `semaphore_controller_scale_decisions_total` | each `ScaleReport` | `decision`: allocated, retired, released_dead, released_stale, candidate_allocated, surge_refused, quota_refused, unallocatable |
| `semaphore_controller_reconcile_outcomes_total` | each `ReconcileReport` | `outcome`: adopted, absent, exited, confirmed, quarantined, terminate_retry, stopped |
| `semaphore_controller_uncertain_allocations`, `semaphore_controller_cleanup_pending_allocations` | last reconcile pass (gauges) | none |
| `semaphore_controller_pass_seconds`, `semaphore_controller_pass_errors_total` | each pass | `pass`: renew (errors only), reconcile, scale, refresh |
| `semaphore_controller_lease_lost_total` | fencing or lease expiry ending the scaler | none |
| `semaphore_controller_allocations` | ledger, each tick | `state`: intent, running, unknown, terminating (quarantined orphans excluded) |
| `semaphore_controller_quarantined_allocations` | ledger | none |
| `semaphore_controller_oldest_terminating_seconds` | ledger and allocation timeline: cleanup lag since the allocation entered terminating | none |
| `semaphore_controller_replicas` | replicas on the cluster's workers (removed excluded) | `state`: fixed replica states, else `other` |
| `semaphore_controller_ready_slots`, `semaphore_controller_held_sessions`, `semaphore_controller_warm_idle_replicas` | same | none |
| `semaphore_controller_start_seconds` | replica timeline: last `starting` or `recycling` state → passed gateway probe | `start`: cold_start, recycle |
| `semaphore_controller_launch_seconds` | allocation intent → the worker's first admittable replica | none |

Start timings are read past a timeline sequence watermark, so each start is observed once.
The first refresh only sets the watermark, so history is never replayed. A timeline row that
commits after a later row has already been read can be missed; the ledger stays the authority
for exact timings.

## Evidence

| Check | Result |
|---|---|
| Unit: pass reports become counters, last-pass row counts are gauges, pass errors and durations, bounded labels, nil metrics | Pass; failed to compile first |
| PostgreSQL ([test](../../pkg/directory/appdir/controller_metrics_test.go)): prepared fleet with a real allocator; one worker's replica cold-starts and recycles; one running allocation, one ready replica, one free slot, one warm idle replica; one cold start, one recycle and one launch observed; a second refresh observes nothing new; after release, one terminating allocation with positive cleanup lag; another cluster's allocation never counted | Pass (jobs `ops04s2-pg-1`, `-3`; `-2` failed on a test fixture name clash, fixed in the test) |
| PostgreSQL: `RunScaler` with metrics shows the warm-floor allocation and timed scale passes; a new controller with the same identity fences it, and the lease loss is counted once | Pass |
| Mutation: watermark never advances | Caught (`starts observed twice: 4`, job `ops04s2-mut-1`) |
| Mutation: lease loss not counted | Caught (`lease losses = 0`, job `ops04s2-mut-2`) |
| Mutation: cluster filter dropped from the allocation gauge | Caught (`running allocations = 2`, job `ops04s2-mut-3`) |
| `golangci-lint` on the touched packages | No finding in changed code |
| Full `go test -race ./...` with PostgreSQL, MinIO, Docker and the compiled agent (`SEMA_TEST_DOCKER=1`, `SEMA_TEST_APP_BINARY`) | Pass, 23 packages (job `ops04s2-full-race-1`, cleanup confirmed) |

## Not covered (slice 3)

- Relay and worker agent metrics (relay sessions, ports and bytes; GPU baseline and recycle on
  the worker), usage drift, correlation IDs in logs, alert rules, and metrics on
  `prepared-worker` and `turn-relay`.
- Gateway-side queue depth: admission wait is timed (slice 1), and demand waiters are visible
  through the scale decisions, but no live waiter gauge exists yet.
- No hosted metrics store (STAGE-01).
