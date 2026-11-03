# bench — SemaphoreInf benchmark + chaos harness (Sim agent, Wave 1)

Plan contract: `docs/plan/05-testing.md` — §1 invariants I1–I6, §2 test pyramid
(deterministic simulation / chaos / perf rows), §3 chaos catalog CH-01..CH-30, §7 pass
thresholds (the report format's pass/fail switch).

## Layout (skeleton; engine seams raise `NotImplementedError` and name the plan section that fills them)

- `src/semaphore_bench/sim/fleet.py` — deterministic fleet value types (`GpuHost`,
  `FleetSnapshot`, `SessionReq`) + `SimClock` (controllable virtual time, never
  wall-clock); `apply_fault` is the unimplemented fold seam.
- `src/semaphore_bench/sim/inject.py` — scriptable fault-inject format: kill-runner,
  kill-transport, lease-expiry race, gateway restart, slow client; `FaultScript` timeline.
- `src/semaphore_bench/scenarios/catalog.py` — declarative CH-01..CH-30 registry (name +
  asserted invariants; import-time completeness gate).
- `tests/` — catalog completeness gates (CI-verifiable, no engine needed).

## Run

```sh
uv sync --dev
uv run python -m pytest tests
```

…or from the repo root: `bench/.venv/bin/python -m pytest bench/tests`.

Wave-4 integration (plan 08 §2) wires catalog rows to inject scripts and the 05 §7
report format. (A scaffold-era `bench/scenarios/` stub docstring was removed at merge — the
real package lives at `src/semaphore_bench/scenarios/`.)
