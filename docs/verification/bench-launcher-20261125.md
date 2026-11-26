# Bench freeze launcher (plan 23 Phase 1, offline wiring) — Q-010

- Date: 2026-11-25
- Environment: **local** (no cloud, no paid run, no GPU; `--freeze` and `--run` are
  operator-executed)
- Acceptance trace: `docs/agent-queue.md` Q-010 (user-queued 2026-11-25 under "queue the
  tasks for step 1"). Plan 23 §7 build items 1-2.

## What changed

- `infra/validation/bench_observation.py` (new): campaign constants (`CAMPAIGN_NAME`,
  `BENCH_WORKLOADS=("bench-echo",)`, `MINIMUM_SAMPLES=100`, `ENVELOPE_USD=20`,
  `MAX_WALL_CLOCK_S=4*3600`) and `validate_lane(plan)` pinning the campaign identity, the
  n>=100 requirement, the single-attempt no-retries envelope and the four-hour ceiling.
- `infra/validation/bench_launch.py` (new): `--freeze`/`--check`/`--report`/
  `--terraform-preflight`/`--run`, modeled on `r8_launch.py` but single-lane, reusing the
  retained qualified L40S bake and the config-driven Stockholm topology.
- `infra/validation/tests/test_bench_observation.py` (new): 9 tests for `validate_lane`.

## Gates (exact commands and exit codes)

| Command | Exit | Result |
|---|---|---|
| `infra/validation/.venv/bin/python -m pytest infra/validation/tests/test_bench_observation.py -q` | 0 | 9 passed |
| `infra/validation/.venv/bin/python -m pytest infra/validation/tests -q` | 0 | 533 passed, 7 skipped |
| `infra/validation/.venv/bin/python -m py_compile infra/validation/bench_launch.py infra/validation/bench_observation.py` | 0 | ok |
| `ruff check` + `ruff format --check` on the three files | 0 | clean |

`--check` re-validates a frozen plan with zero cloud calls (`validate_lane` +
`staging_w0.validate`). `--freeze` (read-only AWS discovery) and `--run` (paid) were not
run; they require the staging credential bridge and operator approval respectively.

## Known limitations (blocking for the paid run, not for this slice)

- **`bench-echo` is not yet a registered suite workload.** `bench_launch.py --run` invokes
  `staging_suite.py --workload bench-echo`, which does not exist until Q-013
  (register the workload, wiring `infra/localstack/benchmark.py` into the suite). A
  pre-ledger `--image-preflight` pass runs before `approve()`, so an unregistered workload
  or a stale image fails cleanly before the ledger is mutated; the paid run (Q-012) is
  gated on Q-011 and Q-013.
- `ENVELOPE_USD=20` is the R8 single-lane placeholder (`shortcut:` comment); confirm the
  Phase 1 cost with the operator before the paid run.
- Bench approvals share the `r7_authorizations` ledger namespace (required for `claim()`);
  the dispatch labels the bench lane as "R7". Not fixed here (ask-gated edit to
  `r7_authorization.py`).
