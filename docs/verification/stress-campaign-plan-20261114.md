# Stress-testing campaign in staging: plan (2026-11-14)

**Status: direction approved on 2026-11-14. The user authorized proceeding toward W0
on 2026-11-16 and directed that its packet omit a spending cap.** The
campaign runs after the prerequisites for its window in [plan 18, STAGE](../plan/18-platform-blueprint.md#stage--staging-environment-and-stress-campaign). Each window
needs its own frozen plan, cost estimate, explicit approval and fresh process-only credentials.
The standing [Testing 18 plan and session log](../plan/testing-18.md) governs execution
and records every attempt.
Writer: `claude-92dd2553-stressplan-20261114`.

The question: **does the platform survive a real customer's production realtime workload, what
are its real figures, and where does it beat or lose to the alternatives?**

User decisions, 2026-11-14: no local stress campaign; test in production-like staging; build
properly first using the platform's own capabilities; staging runs in test windows; own AWS
account; GPU profile after the CORE-06a review.

## 1. Rules

- Product failures stand as results. Only unforeseen execution errors that prevent valid
  observation qualify for a correction during the window. Apply the
  [Testing 18 session rules](../plan/testing-18.md#session-rules).
- Every window, run, failure and figure gets a dated report, including aborted windows.
- Freeze each window's scope and record estimate and actual cost. W0 runs under the user's
  2026-11-16 direction and has no spending cap. Later GPU work follows its existing allowance
  and reservation process. No push or fast-forward of `main` without approval.
- Credentials only in process environment; never in files, reports or handovers.

## 2. Metrics from the platform and reference clients

The [plan 18 performance targets](../plan/18-platform-blueprint.md#performance-targets) were
added on 2026-11-16. Freeze the applicable proposals and workload-specific thresholds with
each window. Report a proposed product target separately from the window's pass criteria.
Short windows measure controlled admission behavior. Monthly availability needs a longer
observation period. Keep raw client timing, platform-added timing and policy-adjusted billing
reconciliation as separate measurements.

| Metric | Definition | Platform source |
|---|---|---|
| Launch to admittable | Allocation intent → first replica passes the gateway-path probe, split into VM boot, enrollment, download, verification, app start, probe | Launch-chain ledger, OPS-04 |
| Cold start and recycle | Per-step durations, per-revision p50/p95/p99 | Replica timeline, OPS-04 |
| Admission latency | WebSocket request → upgrade; WebRTC create → `201`; queued wait reported separately | OPS-04, `sema-app load` |
| Attach latency (WebRTC) | `201` → signaling open → ICE connected → first media | Reference client, relay |
| Time to first useful output | First input → first output frame, measured at the receiving client | Reference clients, OPS-04 |
| Media continuity | Longest receive gap after first output (trailing silence included), per 10 s window | Reference clients |
| Session success | ok / admitted and ok / offered, every failure with a reason; planned abandons excluded | `sema-app load` |
| Failed and denied minutes | Σ (planned − healthy delivered) for admitted failures; refused demand reported separately | `sema-app load` |
| Platform and relay overhead | Paired direct and platform measurements with RTT, per-hop timing and added frame-gap variation. Include timing uncertainty for one-way latency. Record relay CPU, memory, ports and bytes. | OPS-06, gateway, relay and reference clients |
| Metering accuracy | One settled row per connected logical session. Report raw client-observed duration, reconnect or lease-policy adjustments, and the remaining absolute difference. | Usage export (OPS-01), reference clients |
| Cost per successful session-minute and warm waste | Price allocation phases including idle, surge, failures and recycle once per resource interval. Include storage and network. Divide total cost by successful minutes. Report idle GPU-minutes per served minute and reconcile actual costs after settlement. | OPS-07, ledger and provider bill |
| Useful minutes per GPU-hour and GPU use | Count useful minutes at the fixed workload SLO. Report memory and utilization for each device and replica generation, with session scope where attributable. | OPS-09, client observations and lifecycle ledger |
| Forecasts and measured outcomes | Join capacity and warm-floor predictions to measured results. Track error by horizon and evaluate against declared capacity or a static floor. | OPS-08, INTEL-01, INTEL-03, INTEL-08 |
| Target attainment | Where a run freezes a latency or cadence proposal, report eligible sessions and observed misses at that version of the target. Use report-only mode during staging. | OPS-10, reference clients and usage export |
| Leaks after cleanup | Holds, non-terminal sessions, unrevoked relays, non-terminal allocations, pending cleanup; tagged AWS resources after teardown | Status (CLI-07), teardown listing |
| Control-plane health | CPU, memory, goroutines, DB connections, lock waits, replication lag | OPS-04, managed database metrics |
| Generator health | Generator CPU and send-tick lateness; above 70 % CPU or 10 ms p99 lateness marks the run generator-bound | `sema-app load` |

Latencies are reported as p50, p95, p99 and max with sample counts.

## 3. Workloads

| | Voice agent (WebSocket) | Realtime video (WebRTC) |
|---|---|---|
| CPU windows | Echo app, 20 ms frames | `apps/fixtures/webrtc-media`, VP8 down, controls up at 10 Hz |
| GPU windows | The voice model (STAGE-04), Opus input at its native cadence | The media fixture on the GPU worker for transport only |
| Session length | Log-normal, median 3 min, p90 8 min, cap 15 min | Log-normal, median 5 min, cap 20 min |
| Behaviour mix | 5 % abandon before first output, 3 % drop and reconnect | 2 % never attach, 1 % attach at 25–29 s, 3 % reconnect |
| Daily shape | Ramp to peak over 10 min, sustain 20 min, burst 2× for 2 min, quiet 10 min, second ramp | Same, interleaved |

Load steps relative to measured capacity C: 0.5 C, 0.8 C, 1.0 C, 1.5 C, 2 C. Two organizations
throughout, one of them abusive in the noisy-tenant test.

## 4. Windows

### W0 — bring-up rehearsal (STAGE-02)

No load. Bring staging up from code and the kept snapshot. Run one session per transport,
join client observations to usage and allocation telemetry, then verify teardown by tag.

### W1 — CPU fleet (CORE-06b, REL-04 and OPS-05 on CPU)

| Test | Pass criteria (proposed) |
|---|---|
| Admission throughput, warm pool | Below saturation: admission p99 ≤ 500 ms, success ≥ 99.9 %, no media gap above 500 ms. Also report attainment of the separate 100 ms warm admission proposal. |
| Paired transport timing | Run same-region direct and platform comparisons for WebSocket and TURN. Report added latency and jitter against the plan 18 proposals, with sample count and timing uncertainty. |
| Production-shaped day, 2 h | Success ≥ 99.5 % of admitted; exactly-once metering; zero leaks |
| Overload to 2 C | Zero oversubscription; excess queued then served or refused with a documented reason; goodput ≥ 95 % of C; recovery to baseline within 60 s |
| Scaling | Cold start under load recorded; no scale-down while sessions wait; no thrash |
| Rollout and rollback under load, both transports | No in-flight session moved or dropped; new sessions reach the new revision after promotion |
| Faults, one at a time under load: gateway crash and drain, controller kill, database failover, worker termination, relay loss, reconnect storm, noisy tenant | Only sessions on the failed component end, each with a reason within idle bound + 5 s and metered once; reconnects inside grace resume; the other tenant's p99 holds; one controller owner; zero leaks |
| Soak, 4 h at 0.6 C | Control-plane memory and goroutines flat (≤ 10 % growth after 30 min) |
| Teardown | Every tagged resource gone; bill reconciled after settlement |

### W2 — single-GPU canary (CORE-06c)

Device visibility, exact image and weights, idle baseline, two fresh generations, then 10
sequential voice sessions, three clients on one slot, one 10-minute sustained session. Measures
boot, preparation and transfer, model load, first audio, recycle with the device-baseline check,
cleanup and cost per session-minute. Collect GPU utilization and memory, compare empty and
populated organization cache paths if included in the frozen run, and verify the prediction and
outcome records on an exact canary profile.

### W3 — two-VM GPU fleet (CORE-06d)

Revision A live while B warms and is promoted; pinning on both transports; saturation refused;
demand scale-up and idle scale-down; worker loss under load; old VM and attachments gone after
drain; overlap cost. Compare capacity discovery and predictive warm capacity against the frozen
declared-capacity and static-floor baselines at matched workload and quality. Report useful minutes
per GPU-hour, forecast error and warm waste saved.

### W4 — competitor comparisons

Two comparisons. **Infrastructure:** SemaphoreInf on EC2 against SemaphoreInf on the second
provider adapter (PROV-08), same workload. **Competitors:** same voice model and weights,
same GPU class, same region where offered, same `sema-app load` workload, each provider
configured per its own documentation. A free desk check first confirms
long-lived WebSocket support, the GPU, prices and the terms on publishing benchmarks. Compared:
cold start and first audio, admission under burst beyond capacity, session isolation (a fixture
that echoes the previous session's last message), sessions surviving a redeploy, metering and
cost per session-minute. Candidates: Modal, Baseten, Cerebrium, RunPod, Fal; the user picks two
or three. No claim beyond what was measured; methodology and raw data kept with any claim.

## 5. Recording

- One dated report per window: `docs/verification/staging-<window>-YYYYMMDD.md` with a JSON
  companion (workload hashes, release identity, environment, per-test metrics, pass or fail per
  criterion, failures, teardown listing, cost).
- An attempt entry in [Testing 18](../plan/testing-18.md#session-log), with recording
  and evidence links and teardown status.
- The curated state gets one short line per milestone.

## 6. What the user provides

| When | Item |
|---|---|
| Before staging is built | Staging AWS account and region, public Route 53 zone and hostnames, and an OIDC client (PKCE S256) |
| Before W2 | GPU quota for the CORE-06a profile |
| Each window | Approval of the frozen plan and allowance; fresh process-only credentials |
| W4 | Two or three competitor accounts and keys |
