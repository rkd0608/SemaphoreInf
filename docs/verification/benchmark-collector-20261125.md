# Benchmark collector and direct-vs-proxied comparator (plan 23, offline core)

- Date: 2026-11-25
- Environment: **local** (no cloud, no paid run, no GPU)
- Acceptance trace: Plan 23 (`docs/plan/23-performance-benchmark.md`) §7 build items 1-2
  (distribution capture `n -> p50/p95/p99 -> benchmark.json`, separate from the qualification
  `result.json`; the direct-vs-proxied comparator). `CONTINUATION_STATE.json`
  `next_steps` "build the benchmark campaign ... an n>=100 p50/p95/p99 collector". Authorized
  by the operator in-session on 2026-11-25 (the queue has no item for plan 23 yet; the queue
  owner should register one).

## What changed

- `infra/localstack/benchmark.py` (new): `direct_vs_proxied(direct_ms, proxied_ms, *,
  minimum_samples=100)` returns per-arm p50/p95/p99/max (via the existing
  `report.percentiles`) plus the per-quantile overhead delta `proxied - direct`, enforcing
  `n >= minimum_samples` on both arms; `write_benchmark` persists it as `benchmark.json`
  (atomic `report.write_observation`), distinct from `result.json`.
- `infra/localstack/tests/test_benchmark.py` (new): 6 tests.

## Gates (exact commands and exit codes)

| Command | Exit | Result |
|---|---|---|
| `python3 -m pytest infra/localstack/tests/test_benchmark.py -q` | 0 | 6 passed |
| `python3 -m pytest infra/localstack/tests -q` | 0 | 158 passed |
| `python3 -m pytest infra/validation/tests -q` | 0 | 524 passed, 7 skipped |
| `go build ./...` / `go vet ./...` / `go test -race -count=1 ./...` | 0 / 0 / 0 | 32 packages ok (no Go change) |
| `ruff check` + `ruff format --check` on the two new files | 0 | clean |
| `python3 infra/localstack/stack.py check` | 0 | full stack boot, checks, teardown verified |

The `--fail-before / --pass-after` shape does not apply to an all-new module; the tests
prove the collector math and the n-gate directly.

## Scope and status

- **GPU-04 (`TIMING_ERROR_MS=25` in `infra/localstack/gpu_workers.py`) is still live.** This
  slice only lands the comparator's offline core; nothing in the repo calls
  `direct_vs_proxied` yet. The suite wiring that retires GPU-04 and drives direct-vs-proxied
  through the real gateway is the next slice (bench freeze launcher, proposed in
  `docs/agent-proposals.md`).
- No gate, threshold, fixture or credential was touched.

## Deferred (not required by plan 23)

- Non-positive latency samples (clock skew / harness bug) flow into the deltas unchanged;
  plan 23 does not require a guard. Revisit if a live run produces negative matched-echo ms.
- The module has no production caller until the bench freeze launcher lands; it can drift
  from the eventual harness wiring.
