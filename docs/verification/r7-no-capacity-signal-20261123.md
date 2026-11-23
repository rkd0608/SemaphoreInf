# Warm-start slot-bound refusal signal (R7 starvation observability), 2026-11-23

User-directed slice (proposal 1 of the 2026-11-23 proposer batch in
`docs/agent-proposals.md`; not a queue item). Not a fix for the R7 run failure itself:
it makes the failure mode observable instead of silent.

## What R7 showed

Run `s5-20261123-1556-a3bc` (`dist/r7-session-20261123-retry/run-r7/result.json`): all
bootstrap stages passed; gpu-echo starved for 600 s with `replicas: []`,
`allocations: []`, `recent_failures: []` and empty placement-refusal journals. Cause:
`pkg/directory/appdir/scaler_prepared.go` (single-scheduler path) and `fleet.go` (fleet
path, which the controller runs via `RunFleet`) returned `ErrNoCapacity` for warm
(non-surge) starts without any counter, log or metric, leaving the app at
`waiting_for_replica` with no evidence.

What `ErrNoCapacity` means here: the revision's or app's slot bound is fully held in
the allocation ledger (allocator.go:448-469 — intents, running, unknown and
terminating all count) while live supply is below demand. A dead or released worker
keeps its slot until reconciliation; demand waits. Whether that is what held the R7
slots is a hypothesis — the run's ledger was empty at timeout, so the held-slot and
the never-enrolled-worker hypotheses are both open and the worker-side cause remains
**unverified**. This slice does not resolve it.

## Change

- `ScaleReport.NoCapacity` counts warm starts refused with `ErrNoCapacity`
  (`scaler.go`, `scaler_prepared.go`, `fleet.go`).
- The pass log includes `no_capacity` and triggers on it.
- `ControllerMetrics.observeScale` exports `scale_decisions{decision="no_capacity"}`.
- First starved start per cluster/app/revision logs
  `Warn "revision or app slot bound fully held; demand waiting for a live worker"`; the
  episode clears on the revision's next successful create on any placement in the
  fleet. In-memory only — a slot-bound wait is transient and deliberately not a
  placement block (R6 MC-03/05 lesson). An entry whose revision is deleted or
  superseded mid-episode lingers until a create or process restart: bounded by the
  number of distinct starved revisions, never re-read.

## Tests

- `TestPgPreparedFleetWarmStartNoCapacityIsCounted` (single-scheduler path): warm
  floors filled, never reconciled, waiters queued, released worker holds its slot.
  Asserts the counter (1), the once-per-episode warn naming the app, that a second
  starved pass does not re-warn, that a reconciled create ends the episode (a second
  released-worker starvation warns again: 2 total), and the exported metric.
- `TestPgFleetWarmStartSlotBoundRefusalIsCounted` (`fleet_test.go`, the
  production `RunFleet` path): same recipe across two placements, cheapest-first;
  asserts the counter, one warn in the episode, episode clear on success with a fresh
  warn in a second episode, and the metric.
- Coverage gap, stated plainly: both second episodes starve the same allocator that
  warned first. The fleet-wide cross-placement clear loop is implemented but not
  covered by these tests.
- Failed before the change: `got.NoCapacity undefined` (field absent — compile
  failure of the new test, shown before implementation).
- Gates: `go build ./...` clean; `go vet ./...` clean (0 findings);
  `go test -race -count=1 ./...` exit 0 with 32 packages ok and 0 failures on a
  disposable local PostgreSQL 17. Full post-fix log:
  `dist/r7-session-20261123-retry/full-go-race-final.log` (a pre-fix full run also
  exited 0).
- Environment label: **local** (real PostgreSQL 17, fake providers, race detector).
  No simulated-GPU or hosted claims; does not qualify R7 GPU-01..04.

## Known silent paths not covered (out of scope, recorded for the next proposal)

- `scaler_prepared.go` `startPreparedTurns` drops non-surge starts when `hasRoom()`
  is false (cluster/fleet cap reached) — counted only for surge.
- The legacy unprepared `Allocate` path (`scaler.go` `ScaleOnce`) still swallows
  `ErrNoCapacity`.
- `fleetPass.start` returns on `ErrNoCapacity` without trying the next placement
  (pre-existing behavior; now at least visible via the counter).
