# Pre-M0 hop timing and evidence guardrails

2026-12-08 ET. Local preparation for the user's Plans 24–28 backlog request.
No paid resource, hosted deployment, live permission change or teardown was performed.

## Observed gap and change

Standard `report.summarize_client` omitted the existing per-session `server_setup_ms` data.
The L2 workload selected only sessions with admission timings when judging P8, allowing a fast
subset to satisfy its percentile check even when other successful sessions lacked measurements.
M0 previously required manual packet flagging and a separate `inputs.benchmark` marker to
enable response timing.

- Freeze config accepts a strict boolean `plan31_m0`, refuses M0 outside the suite, preserves
  the flag in the hashed packet and uses the existing four-hour M0 invocation bound on H100.
- M0 bootstrap enables Server-Timing without requiring a raw direct-arm endpoint. Ordinary
  stacks retain the existing opt-in response headers and always-on aggregate metrics.
- Standard JSON and Markdown reports include known gateway stage distributions and per-stage
  measured/missing counts against **successful sessions**. The benchmark collector uses the same
  filtering. Invalid, negative, nonfinite, boolean, string, out-of-bound and unknown stage values
  are not samples. Missing values stay absent rather than becoming zero.
- L2 P8 requires admission timing for every successful session at capacity as well as its
  existing p50/p99 bounds. P5 also refuses an incomplete successful-session timing sample.
  Failed/unadmitted requests remain outside this timing population.
- M0 row selection requires the explicit M0 packet; live execution and image preflight require
  `--keep`. Explicit teardown bypasses workload-selection checks. L2 outside M0 needs the
  existing benchmark marker so it cannot spend a run with timing knowingly disabled.

Connect/TLS may be absent on reused connections; ingress check may be absent on direct routes.
Upstream includes ingress check, and total includes the other stages. They must not be summed.
No lifecycle, admission algorithm, model protocol, warm-floor default or production header default
changed.

## Local verification

`infra/validation/.venv/bin/python -m pytest infra/localstack/tests infra/validation/tests -q --tb=short`:
**1231 passed, 7 skipped**. Includes report retention with unavailable live sources, valid and
missing hop timings, reused-connection omissions, invalid samples, L2 partial-coverage refusal,
M0 preflight, boolean/suite refusal, simulated freeze/validation and bootstrap payload checks.
The skipped optional checks are not claimed as proof.

The first broad run inside the filesystem/network sandbox could not bind loopback sockets
(`PermissionError: [Errno 1] Operation not permitted`). The complete rerun with local socket
access passed. These suites use local/simulated boundaries; this is not real AWS, Nebius or GPU
evidence. Ruff on touched Python files and `git diff --check` are required before closeout.

Hosted exit: rebuild and freshly freeze the candidate, run the unchanged M0 rows on the approved
kept stack, retain actual setup samples and coverage in each load report, and evaluate L2 with
the database and timing instrumentation read back. Database guardrails, hosted delivery/cache,
network hardening, inventory and economics retain their separate open gates in the
[build/proof order](../plan/pre-m0-backlog.md).
