# Stress-testing campaign in staging: plan (2026-11-14)

**Status: direction approved by the user on 2026-11-14; no window is approved or priced.** The
campaign runs only after the build listed in [plan 18, STAGE](../plan/18-platform-blueprint.md#stage--staging-environment-and-stress-campaign). Each window
needs its own frozen plan, cost estimate, explicit approval and fresh process-only credentials.
Writer: `claude-92dd2553-stressplan-20261114`.

The question: **does the platform survive a real customer's production realtime workload, what
are its real figures, and where does it beat or lose to the alternatives?**

User decisions, 2026-11-14: no local stress campaign; test in production-like staging; build
properly first using the platform's own capabilities; staging runs in test windows; own AWS
account; GPU profile after the CORE-06a review.

## 1. Rules

- A test failure is a result, not a blocker. Defects found are reported and brought to the user.
  Code changes during a window only unblock a test, each recorded with the failing observation.
- Every window, run, failure and figure gets a dated report, including aborted windows.
- No spend without the window's frozen plan and approval. Recorded reservations already equal
  the $254.31 ceiling, so each window needs a new allowance. No push or fast-forward of `main`
  without approval.
- Credentials only in process environment; never in files, reports or handovers.

## 2. Metrics (all from the platform)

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
| Relay overhead | Added RTT and jitter versus direct; relay CPU, memory, ports and bytes per session | Relay metrics, reference clients |
| Metering accuracy | Exactly one settled row per connected session; per-session \|metered − client-observed\| | Usage export (OPS-01) |
| Cost per session-minute | Ledger replica-hours × declared price ÷ successful session-minutes, plus warm-idle cost; reconciled with the AWS bill after settlement | Ledger, AWS Cost Explorer |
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

No load. Bring staging up from code and the kept snapshot, run one session per transport, tear
down, verify teardown by tag. Proves the window procedure and times it.

### W1 — CPU fleet (CORE-06b, REL-04 and OPS-05 on CPU)

| Test | Pass criteria (proposed) |
|---|---|
| Admission throughput, warm pool | Below saturation: admission p99 ≤ 500 ms, success ≥ 99.9 %, no media gap above 500 ms |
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
cleanup and cost per session-minute.

### W3 — two-VM GPU fleet (CORE-06d)

Revision A live while B warms and is promoted; pinning on both transports; saturation refused;
demand scale-up and idle scale-down; worker loss under load; old VM and attachments gone after
drain; overlap cost.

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
- A campaign index `docs/verification/stress-campaign-index.md`.
- The curated state gets one short line per milestone.

## 6. What the user provides

| When | Item |
|---|---|
| Before staging is built | Staging AWS account and region; Route 53 domain; OIDC client (PKCE S256); GPU quota request for the CORE-06a profile |
| Each window | Approval of the frozen plan and allowance; fresh process-only credentials |
| W4 | Two or three competitor accounts and keys |
