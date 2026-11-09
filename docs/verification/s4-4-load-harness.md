# S4.4 evidence: load, reliability and cost harness (2026-11-08)

- **Task:** plan 13 S4.4 (user: "Yes, start S4.4"). S3 stays open; it is not waived.
- **Design:** [ADR-062](../adr/0062-load-reliability-cost-harness.md).
- **Spend:** CPU only, no cloud or GPU.
- **Result: PASS.** The frozen S4.5 proposal is written but **not approved**.

## What was built

- **`pkg/loadtest`, run with `sema-app load --workload w.json --out report.json`:**
  - The workload is an immutable JSON file whose hash goes into the report: strict decoding,
    with no unknown fields, bounds and exactly one first-media matcher.
  - The **probe is data**: setup and media messages as text or base64, a cadence, and a
    first-media matcher (binary prefix in hex, or a text substring). The gateway stays a pure
    pass-through.
  - **Measured per session:** server session ID, queue wait (request to upgrade), first-media
    time, messages sent and received, the longest receive gap **including trailing silence**,
    and the outcome.
  - **Outcomes:** `ok`, `refused`, `connect_error`, `no_media`, `media_stall` and
    `disconnected`. Every failure carries a reason.
  - **Reports:** a summary (success rate, queue-wait, first-media and gap percentiles), usage
    reconciliation (missing, duplicate and unattributed rows, never dropped), and a cost
    estimate.
- **Cost estimate** from the allocation ledger and declared prices: replica-hours inside the run
  window, plus control-plane hours. The result is cost per **successful** session-minute,
  failed and idle capacity included, plus warm-idle cost per hour. It is labelled "estimate,
  not billing".
- **Endpoints:** `GET /v1/usage/sessions`, scoped to the tenant, and
  `GET /v1/operator/allocations?cluster=`, admin only.

## Proof

**Unit tests (`pkg/loadtest`)** run against an in-process fake gateway that can be saturated,
stall or disconnect. They passed 3 times under `-race`:
- overlapping sessions are fully measured;
- saturation is attributed as `refused` (503 with no session ID);
- `disconnected`, `no_media`, `media_stall` and `connect_error` are each attributed with a
  reason;
- reconciliation detects missing, duplicate and unattributed usage, and ignores other apps;
- the cost arithmetic keeps idle and failed capacity in the denominator;
- invalid workloads are refused and valid ones hashed.

**A real harness bug was found by these tests:** a model that went silent until the session
ended never registered a gap, because no later frame arrived to close it. Trailing silence now
counts.

**Real fleet (`TestS44LoadHarnessAgainstScaledFleet`).** The real CLI ran against the S4.3
setup: control-plane containers, a gateway queue timeout of 3 s, and a real controller scaling
contained-agent containers (echo, `min_warm 1`, `max_replicas 3`).

| Scenario | Result |
|---|---|
| Saturation: 6 concurrent clients, 5 s sessions | **3 ok, 3 refused.** Usage clean (3 matched, nothing missing, duplicated or unattributed). Queue wait p95 1168 ms, including scale-up of 2 containers. First media p95 207 ms. Cost computed: replica-hours > 0, warm idle $4.00/h at the declared $4/GPU-h |
| An agent container killed mid-run (2 sessions, 8 s) | **1 ok, 1 `disconnected` with a reason.** The lost session was still metered exactly once, and usage was clean |
| Cleanup | No open sessions or waiters. Delete released every container, and invariants held |

**Second real-fleet run:** the same outcomes (3 ok and 3 refused; 1 ok and 1 disconnected), usage
clean in both, queue wait p95 1368 and 1258 ms, and no containers left. The full
`go test -race ./...` passes, and golangci-lint is clean on the S4.4 files.

## S4.5 proposal

[Frozen campaign proposal](s4-5-campaign-proposal.md), **not approved**:
- Moshi on Modal H100s, `max_replicas 2`;
- six phases, including a 10-minute sustained session;
- pass criteria;
- a **$18.50** envelope.

Four CPU blockers remain before asking for approval: the Modal provider adapter, an
advertised-URL option for tunnels, an Opus input fixture, and a full CPU rehearsal.

## Limits

- **CPU timings only.** Echo answers instantly, so the latencies are not model latencies.
  Real cold-start and first-audio numbers come only from S4.5.
- **Cost is an estimate** from declared prices and ledger lifetimes, not provider billing.
  Image build, storage and network are not included.
- **Duration bound.** Sessions ran for seconds. No duration or stability claim is made beyond
  what was run.
