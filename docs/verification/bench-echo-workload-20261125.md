# bench-echo workload: direct-vs-proxied via a raw same-GPU container — Q-013

- Date: 2026-11-25
- Environment: **local** (no cloud, no paid run, no GPU)
- Decision: the direct arm dials a **raw same-GPU container** (the echo app deployed
  outside the platform, reachable directly) rather than the platform worker, per the
  user's 2026-11-25 decision. The reviewer's blocking finding drove this: the worker
  ingress is gateway-mTLS-only (`pkg/ingress/worker.go`) and serves the app-spec path,
  not `/v1/apps/{app}/sessions`, so a client cannot reach a worker "directly".

## What changed

- `infra/localstack/gpu_workers.py`: `bench_echo(run)` deploys echo, runs the proxied arm
  (through the gateway) and the direct arm (the raw container's `wss://` endpoint read
  from `inputs["benchmark"]["raw_endpoint"]`), then writes `benchmark.json` via
  `direct_vs_proxied`. `matched_echo_ms` extracts served sessions' latencies. `bench-echo`
  is registered in `GPU_WORKLOADS`.
- `infra/validation/bench_launch.py`: `--freeze` now requires `--raw-endpoint` and pins
  `inputs["benchmark"]["raw_endpoint"]`.
- `infra/localstack/tests/test_bench_echo.py`: 3 tests (registration, extraction, and a
  simulated run producing `benchmark.json` with the overhead delta).

## Gates (exact commands and exit codes)

| Command | Exit | Result |
|---|---|---|
| `python3 -m pytest infra/localstack/tests/test_bench_echo.py -q` | 0 | 3 passed |
| `python3 -m pytest infra/localstack/tests -q` | 0 | 161 passed |
| `infra/validation/.venv/bin/python -m pytest infra/validation/tests -q` | 0 | 533 passed, 7 skipped |
| `ruff check` + `ruff format --check` on the changed files | 0 | clean |
| `infra/validation/.venv/bin/python -m py_compile infra/validation/bench_launch.py` | 0 | ok |

## Remaining for the paid Phase 1 run

- Q-014 (provision the raw same-GPU container) — the actual bare deployment that produces
  the `wss://` endpoint; approval: paid-run, operator-launched.
- Q-011 (freeze) — now gated on Q-014's endpoint; Q-012 (run) gated on Q-011 + Q-013 + Q-014.
