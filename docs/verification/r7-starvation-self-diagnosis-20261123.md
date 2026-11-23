# Simulated gpu-echo starvation self-diagnosis, 2026-11-23

User-directed slice (proposal 3 of the 2026-11-23 proposer batch; depends on slice 1,
[r7-no-capacity-signal-20261123.md](r7-no-capacity-signal-20261123.md)).

## What changed

A starved warm start now diagnoses itself in the failure record, instead of R7 run
`s5-20261123-1556-a3bc`'s three empty arrays:

- `workloads.Run.wait_slots` — at the timeout it reads the controller journal once
  (`slot_wait_reason`, mirroring the existing `copy_failure_detail` pattern) and the
  raised `TimeoutError` carries the controller's own line, e.g.
  `gpuecho did not reach 1 slots in 600s: slot bound fully held: level=WARN ... app=gpuecho ...`.
  A journal-read failure leaves the plain timeout message unchanged.
- `failure_snapshot`'s `controller_journal` collection adds the
  `slot bound fully held` phrase (next to cannot-be-placed / placement-refused /
  artifact-copy), so `failure_evidence` in `result.json` keeps the warn lines after
  teardown.

## Tests (simulated; in `test_gpu_workers.py`)

- A gpu-echo-shaped run (`app=gpuecho`, warm=1) against a stack whose placement never
  offers a slot and whose controller log holds the slot-bound warn: `wait_slots`
  raises a TimeoutError whose message names the app, the slot wait and the warn;
  `failure_snapshot()["controller_journal"]["slot bound fully held"]` keeps the warn
  line with `app=gpuecho`; a stack with an unreadable journal keeps the plain
  `did not reach 1 slots in 0s` message (no-regression guard).
- Suite: localstack pytest 121 passed (3 new), infra/validation 496 passed/7 skipped,
  ruff clean.

## Scope and honesty

- Simulated only: a fake stack and journal lines; no real controller, PostgreSQL or
  Nebius call. The journal phrases match the real controller's shipped strings from
  slice 1 (`scaler_prepared.go`), which the fleet/single tests pin.
- Not covered: fail-fast (shortening the 600 s workload wait when the warn appears —
  the journal is read once at the timeout, not per poll, because a grep per poll costs
  more than the wait); the worker-side capture is slice 2's
  `worker-evidence.json`.
