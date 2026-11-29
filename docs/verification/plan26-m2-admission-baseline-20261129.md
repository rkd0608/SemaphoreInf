# Plan 26 M2: quota waiters keep arrival order, and the baseline wait is measured, local, 2026-11-29

Local only. No cloud, no new authorization. Two items from the M2 reliability track
([Plan 26](../plan/26-developer-journey.md) section 0).

## 1. Quota waiters are admitted in arrival order

`TestPgQuotaWaitsAreAdmittedInArrivalOrder` failed most runs with "first admitted after the
release: c, want b" (4 of 5 on 2026-11-28, also on `e75c4fc`; 3 of 5 here before the fix, on
PostgreSQL 17 in a throwaway container).

**Cause.** A grant arriving while others wait asks `behindWaiters` whether it must queue
(plan 25 D0). That check compared only the **free replica slots** with the waiters ahead. In the
test the replica has two slots and the organization a one-session quota. When the first session
ended, C saw two free slots and one waiter ahead (B), so it was not "behind", and whichever of B
and C retried first after the release took the only quota place. The capacity variant of the test
(one slot, no quota) never failed, because there the free slots are the scarce thing.

**Fix** (`pkg/directory/appdir/admit_pipeline.go`, `sessions.go`):

- The admit prefix now also records `quotaRoom`, the sessions the organization and app limits
  still allow (the tighter of the two; -1 with no limit).
- `behindWaiters` treats the places left as the smaller of the free slots and the quota room.
  When the quota room does not exceed the waiters ahead, the arrival queues behind them.
- Such a wait is recorded as a **quota** wait, not a capacity wait, so it is not counted as demand
  for workers (the test's own assertion).

| Check | Result |
| --- | --- |
| `TestPgQuotaWaitsAreAdmittedInArrivalOrder` before | 3 of 5 runs failed |
| same, and `TestPgCapacityWaitsWithDeadlineAreAdmittedInArrivalOrder`, after, `-count=10` | 20 of 20 pass |
| new `TestQuotaRoom` (table, 6 cases) | pass |
| `go test -race ./pkg/directory/appdir` on PostgreSQL 17 | pass, 119.6 s |

## 2. The recycle's device_baseline step is measured per pass

Phase 2b measured `device_baseline` at about 4.46 s per recycle for the echo app (both
serving-check modes), and the cause was unverified. The wait polls every second; each pass samples
device memory and, once memory is back, lists compute processes. Only the step's total was
recorded.

**Change** (`pkg/agent/engine_restart.go`, `app_replica.go`): every baseline wait now records a
`BaselineWait`:

- `passes`, `memory_passes` (memory still above baseline plus tolerance, or the sample failed),
  `process_passes` (memory back but compute processes still listed);
- `sample_ms` and `process_list_ms` (time inside the sampler and the lister), `total_ms`,
  `poll_ms`, and `accepted`.

The last wait is exposed as `release_baseline_wait` in the replica's execution status, beside
`release_residue_mib`. It is recorded on failure too.

| Check | Result |
| --- | --- |
| new `TestBaselineWaitReportsItsPasses` (2 memory passes, 1 process pass, then accepted) | pass |
| new `TestBaselineWaitIsRecordedWhenItFails` | pass |
| existing supervisor tests (`-race`) | pass |
| `go test -race ./pkg/agent` | 15 failures, all the known echo source/spec drift (8 tests, 5 subtests); none in the supervisor |

**Not yet known.** Which part of the ~4.5 s is memory release, process exit or `nvidia-smi` cost
needs a GPU run; this only makes it visible. Like `release_residue_mib`, the new field is in the
worker's execution status but not yet copied into `benchmark.json` (the Phase 2b follow-up).

## Later the same day: the device release reaches the benchmark export

GPU workers (those that list compute processes) now report one more recycle step,
`device_processes`, when device memory first returns to baseline. The `/starts` timeline therefore
splits the old `device_baseline` into **memory release** (`device_baseline`) and **compute-process
exit** (`device_processes`), and `recycle_steps_s` carries both into `benchmark.json` with no new
transport. Comparing with Phase 2b means adding the two.

| Check | Result |
| --- | --- |
| `TestRestartReportsDeviceProcessesOnceWhenProcessesAreListed` (`-race`) | pass: steps stop, baseline, processes, application; reported once over 2 lingering passes |
| `TestStartTimingsRecycleSplitsTheDeviceRelease` | pass: device_processes accepted and timed as its own step |
| `test_recycle_steps_carry_the_split_device_release` | pass |

`release_residue_mib` (MiB, not time) still stays in the worker's local status only.

## Still open in M2

- Run worker-kill with the new RS-01 judgement on a stack.
- `release_residue_mib` into the benchmark export, for sizing the baseline tolerance.
