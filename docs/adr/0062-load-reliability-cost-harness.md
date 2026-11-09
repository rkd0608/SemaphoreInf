# ADR-062: Load, reliability and cost harness with a data-driven protocol probe

- **Status:** Accepted 2026-11-08. This is plan 13 task S4.4, approved by the user: "Yes,
  start S4.4".
- **Builds on:** ADR-058 (usage) and ADR-059 to ADR-061 (allocation ledger, scaling).

## Decision

1. **Workload is an immutable JSON file.** It holds:
   - the app and session count;
   - the arrival ramp (concurrency and interval);
   - session duration and the media cadence;
   - the probe;
   - the price inputs.

   Its SHA-256 is recorded in every report, so results are tied to exact inputs.

2. **The probe is data, not model code.** A probe declares:
   - **a send script:** messages as text or base64 binary, sent once or repeated at the
     cadence;
   - **a first-media matcher:** a binary prefix in hex (for example Moshi's `01` audio kind), or
     a text substring (for example `response.output_audio.delta`).

   The gateway stays a pure pass-through. Protocol knowledge lives only in the workload file,
   and a pre-encoded media fixture can be supplied there.

3. **Each session records:**
   - client index and server session ID;
   - request time, upgrade time (the queue wait), and the first matched media time;
   - messages sent and received;
   - the longest receive gap (continued media);
   - end time and outcome.

   Every failure carries a reason. Refusals are the 503 or 429 capacity responses. A
   media stall is a receive gap beyond the workload's bound. A disconnect is the upstream or
   gateway closing early.

4. **Usage matching.** The harness reads the tenant's per-session usage (a new tenant-scoped
   endpoint) and requires:
   - exactly one usage row for each successful session;
   - no usage row for a refused session;
   - no usage row the harness cannot attribute.

   Missing and duplicate rows are reported, never dropped.

5. **Cost.** It is computed from the allocation ledger (a new admin endpoint):

   ```
   replica_hours = Σ allocation lifetimes during the run window
   cost = replica_hours × gpu_hour + control-plane hours × cpu_hour
   ```

   The report includes the cost per **successful** session-minute, so failed, idle and warm
   capacity all stay in the denominator. Warm-idle cost per hour is `min_warm × gpu_hour`. All
   figures are estimates from declared prices, never billing.

## Scope

- **In S4.4:** the harness (`sema-app load`), the endpoints, CPU proofs against fakes and the
  real Docker fleet, and a frozen S4.5 campaign proposal.
- **Not in S4.4:**
  - the Modal provider adapter, the reachable GPU endpoints and the run itself (S4.5, with
    fresh approval);
  - long-duration stability claims beyond what is actually run.
