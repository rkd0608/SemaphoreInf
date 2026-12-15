# Post-M0 admission and gateway recovery, December 14, 2026

Continues the [first remediation batch](post-m0-remediation-20261214.md) under the user's
instruction to go on with the next steps. All evidence here is local. The M0 P8/P5/gateway
failures remain historical failures; no hosted run or default flip occurred.

## Ordinary central grant admission

[ADR-139](../adr/0139-versioned-grant-admission-function.md) records the proposed versioned
contract and selected path. Migration0097 installs `sema_admit_v1`, without replacing an
already installed version. The Go path remains the default. The source is uncommitted.

- `--admission function` opts ordinary organization grants into the SQL transaction. WebRTC
  attachment creation and resident sessions retain Go. Cold cache setup retains existing grant
  resolution; on warm ordinary requests the cache provides only a candidate tenant/spec and
  SQL performs grant authorization, presentation-time recording and the complete transaction.
- Measured warm calls: **Go6 directory round trips /19 statements; function1 round trip /2
  protocol statements**. The first statement installs local timeouts, the second executes the
  function. Both belong to one implicit transaction, so no client decision can accidentally
  commit after a failed SQL invariant check. Setting statement timeout before SELECT was
  exercised with an actual sleeping INSERT trigger.
- Function requests keep quota and queue limits, scarce-only FIFO, exact revision/readiness,
  suspect and agent-lease filters, single-use grant consumption and gateway fencing. A final
  failed consume check rolled back speculative slot/session writes. A same-request repeat
  recovered the original session; another request/gateway could not recover it. Persisted
  duration caps are reloaded on recovery.
- A PostgreSQL protocol wrapper withheld an admitted result until observing the idle
  `ReadyForQuery` that follows implicit COMMIT, then dropped it. The real client recovery path
  returned the existing session; database rows showed one claim per session and no extra hold.
- Go/function/mixed gateways contended for the same two-session quota. All retained that cap.
  FIFO order, refresh at a full queue cap, revoked issuers, invalid warm grants, stale gateway
  epochs, lock timeout, statement timeout and local-setting reset were exercised.
- Useful WebSocket echo output through the actual proxy carries the new optional directory
  and SQL substage timings. No GPU/model or production traffic was involved.

An explicit frozen config input, `admission_mode: "function"`, now travels through plan digest,
packet validation, role payload and bootstrap command. Missing input keeps Go; invalid modes
refuse. No saved packet was edited or live setting changed.

### Bounded injected-latency comparison

The retained comparison alternated50 admissions per mode at concurrency1 on the same local
PostgreSQL, over a650microsecond one-way delay proxy. The actual measured `SELECT1` round trip
was1.852ms p50 /4.892ms p99. Admission observations:

| Mode | Samples | p50 ms | p95 ms | p99 ms |
| --- | ---: | ---: | ---: | ---: |
| Go | 50 | 13.500 | 14.976 | 25.078 |
| Function | 50 | 3.108 | 4.607 | 4.996 |

This is a local structural/performance comparison, not the full L1 saturation matrix or RDS
P8 qualification. The fixture has spare slots and does not measure customer model output,
GPU economics or release tails. Its capacity/hold/grant invariant snapshot stayed clean.
A prior run measured13.265/3.099ms medians; retain both rather than selecting a favorable run.

## P5 instrumentation

The old L2 P5 check compared the entire admission wait to a statement timeout. At twice
capacity it included the approximately six-second wait for the previous session to finish.
The instrumentation now reports the following optional `Server-Timing` fields when benchmark
mode is enabled and the authority actually records attempts:

- `admission`: unchanged total admission duration, still used for P8.
- `admission_db`: summed directory-attempt durations.
- `admission_attempt_max`: longest single directory attempt, including pool/transaction/commit
  recovery and excluding capacity sleeps/concurrency-queue wait.
- `admission_prefix`, `admission_pick`, `admission_writes`: SQL function substage sums, when used.

These are nested measurements, not additive with total admission. Missing instrumentation is
absent, not zero. The load parser and report retain distributions/coverage. L2 now applies its
conservative2s bound to the max attempt, with complete served-session coverage required.
That is not a direct SQL lock measurement or a replacement for F1's lock-timeout test; refused
requests and full hosted lock/failover acceptance retain their separate gates. The old M0
P5 result is not reclassified by this correction.

## Gateway retry and controller rerun evidence

[ADR-095](../adr/0095-client-upgrade-retry.md) updates the shared reference-client retry
schedule to at most10 retries within15s with300ms exponential base,3x growth and a2s cap after
jitter. A server `Retry-After` is never shortened; named-session/capacity/refusal safety rules
and caller deadlines remain. This changes scheduling, not a network timeout for each request.

A loopback WebSocket server returned502 for eight seconds, then accepted. The reference client
recovered with distinct grants. Extreme-jitter schedule tests cover the same eight-second
window, while existing tests cover permanent errors, named sessions, deadline/Retry-After
bounds, browser policy and fresh grants. No existing connected session is replayed by this.
The M0 gateway loss still needs a hosted rerun, and SIGKILL loss is not graceful-drain proof.

The controller-restart harness now reads a fleet's complete `(cluster, epoch)` mapping. It
requires the same placements and a greater epoch for every member, ignores malformed/partial
JSON, and preserves legacy single-controller logs. Tests reject mere topology changes,
unchanged epochs and incomplete evidence. The hosted rerun remains open.

## Receipts and promotion limits

[Source identities and final check receipts](post-m0-admission-20261214.json) record the exact
local snapshot. Relevant local log directories, under
`/private/var/folders/v_/sxq9zc4d1xl7p3zgmd5prw480000gn/T/`:

- `sema-post-m0-dm4f_s3x/test.log`: function correctness/fault/comparison tests, existing Go
  lock/cancellation/round-trip tests, migration-list and artifact CLI integration pass.
- `sema-post-m0-a3oxmqge/test.log`: useful echo through real proxy with attempt timings,
  invalid/warm grant/queue/fence guards and CLI migration guard pass.
- `sema-post-m0-0wc3t3xg/test.log`: reference/load retry regressions, including actual8s outage,
  pass. Broader final affected-package checks are recorded in the JSON receipt.
- `sema-post-m0-254lyub9/test.log`: full affected reference-client/gateway/control/load
  package race suites pass (optional external fixture gates are still distinct).
- `sema-post-m0-fkkxvvzv/test.log`: Python/bootstrap/freeze/epoch/P5 checks,99 passed/1
  optional skip; `sema-post-m0-s_wc6rms/test.log` rechecks30 P5/epoch cases after final cleanup.
- Ruff check/format, Go formatting, shell syntax and diff whitespace checks pass.
- Linux amd64 binary: `/tmp/sema-post-m0-admission-linux-amd64`; final build passed (`sema-post-m0-wtkia5ai/test.log`) with a nonfatal
  sandbox module-stat-cache warning. The root `sema-app` was preserved.

No default changes follow this evidence. Full C1–C4/F1–F5/L1, Linux blackhole, full transport
coverage and exact hosted L2 remain required for promotion. In particular the complete
concurrent-writer lock-order audit is still open. Next work is those selected-path qualification
gates, then the reviewed, freshly frozen hosted Haru/L2 release with exact paid approval.
Tenant-local app names still require a separate identity/namespace migration under ADR-121.
