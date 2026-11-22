# Load time budgets (R5 rerun finding), 2026-11-22

**Finding (staging R5 rerun `s5-20261122-0234-bac2`):** the harness ran every load with a fixed
one-hour subprocess timeout. PL-12's two-hour soak (7200 sessions, one per second) was killed at
04:34 UTC, after exactly 3600 s; the error text (`TimeoutExpired ... timed out after 3600
seconds`) matched the connectivity pattern ("timed out"), so the suite ran the soak a second
time, which was killed the same way. The generator was SIGKILLed, so neither attempt left a
report. The 30-minute local rehearsal soak never reached the limit.

**Fix:**

1. **Budget from the plan.** `planned_load_seconds` follows the generator's own schedule
   (`pkg/loadtest/schedule.go`: a session waits for one of `concurrency` slots, the next starts
   `arrival_interval_ms` later; a profile's longest session counts). `load_budget_seconds` =
   plan x 1.25 + dial allowance + settle + 10 min, never below the old hour. PL-12 at 2 h: plan
   7201 s, budget 10,127 s. Each workload records `load_budgets` (planned and budget) in its
   result.
2. **Graceful stop.** `target.run_command` (now behind both targets' `cli`) sends SIGTERM at the
   budget, gives the generator 180 s to cancel, read usage and write its report, then kills it,
   and raises `CommandOverran`. Checked with the real binary: stopped at the 4 s budget, report
   written with all 50 sessions and `read_failed: true`.
3. **Never retried as a connection failure.** `CommandOverran` is not a `RuntimeError` and its
   text never says "timed out"; `connection_failure` also refuses `TimeoutExpired`.

Tests: `infra/localstack/tests/test_load_budget.py` (planned length for fixed, back-to-back and
profile loads; budget covers the 2 h soak inside the 4 h suite clock; graceful stop keeps the
report; a command ignoring SIGTERM is killed; overruns not retried), seen failing first; harness
84 tests pass.
