# Nebius worker-evidence capture on failed GPU runs, 2026-11-23

User-directed slice (proposal 2 of the 2026-11-23 proposer batch in
`docs/agent-proposals.md`; not a queue item). Companion to
[r7-no-capacity-signal-20261123.md](r7-no-capacity-signal-20261123.md): that slice says
*what* the controller saw; this one preserves *what the worker looked like* before
teardown deletes it.

## Design correction recorded

The proposal's original acceptance — a pre-workload gate that waits for the worker —
was architecturally impossible: `boot_fleet` creates only the worker group, access key
and catalog; the controller launches the worker VM when the first R7 workload's deploy
triggers the scaler. A pre-workload wait can never see a worker and would fail every
R7 run after paying for the full stack. Caught in review; the slice delivers the
reviewer's suggested design instead: **evidence capture after a failed or interrupted
GPU workload, before teardown**.

A pre-deploy worker list API does not exist either (enrollment routes are
worker-facing only) — a future slice could add one; noted as the fail-fast variant.

## Change

- `staging_nebius.py`: `run_workers` (full instance items for the run's label) and
  `worker_evidence` (instances with id/name/status, disk ids, worker-group existence,
  per-instance serial console, all read-only). Every CLI call is bounded at 30 s;
  failures are recorded as evidence, never raised (shortcut: the serial-console verb
  is unverified against the live CLI — a wrong verb records `unavailable:`, and a real
  run's captured error settles the exact form).
- `staging_w0.py`: `StagingRun.capture_worker_evidence` writes
  `work/worker-evidence.json` at 0o600 with a do-not-share warning: console tails can
  contain enrollment material.
- `staging_suite.py`: `final_work` runs in main's `finally` — inside one
  `shielded_from_interrupts()` block it captures evidence (for R7 runs that did not
  complete) and then runs the verified teardown; a capture failure is printed and can
  never mask the outcome or skip teardown. A prior accidental duplicate
  `outcome["status"] = "interrupted"` line is also removed.

## Tests

- `test_staging_w0.py`: capture keeps provider state (instances, serial console, group,
  warning) with a fake CLI; a broken CLI still writes the file with the error recorded.
- `test_staging_target.py` wiring tests: a failed R7 run captures; CPU-only suites and
  complete runs never capture; `final_work` runs capture **before** teardown and
  teardown still runs when capture raises; a SIGTERM raised inside the capture is
  ignored by the shield and teardown still runs.
- Environment label: **local** (fake CLI, no cloud calls). The serial console verb and
  the instance status vocabulary remain unverified until the next real run captures
  them; a wrong verb fails safely into the evidence file.

## What this changes about the next R7 attempt

If the worker never enrolls again, the run directory will contain the worker group's
instance state and its serial console — the two facts the 2026-11-23 run lost. It does
not shorten the workload timeout and does not qualify R7 GPU-01..04.
