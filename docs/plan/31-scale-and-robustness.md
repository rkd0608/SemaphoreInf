# Plan 31 — Scale and robustness: a session platform that holds up at Modal's scale

## Completion status

- [ ] Implementation Done
- [ ] Environment Testing Done

Status — direction agreed with the user on 2026-12-05 ET ("put all those in to Plan 31 and ADRs";
the order of development was left to the agent). Nothing in this plan is built yet. Every paid or
hosted step keeps the fresh, exact approval rule. Targets marked *proposed* are agreed with the
user before the gate that uses them is judged.

ADRs written with this plan: [ADR-126](../adr/0126-worker-owned-slots-and-regional-cells.md)
(worker-owned slots and cells), [ADR-127](../adr/0127-gpu-snapshot-restore.md) (GPU snapshot
restore), [ADR-128](../adr/0128-gpu-health-and-host-quarantine.md) (GPU health and quarantine),
[ADR-129](../adr/0129-overload-protects-admitted-sessions.md) (overload policy),
[ADR-130](../adr/0130-ready-means-streamable.md) (ready means streamable) and
[ADR-131](../adr/0131-shared-worker-hosts-and-isolation.md) (shared hosts and isolation).

## 1. Where we compete

Modal is built around functions and requests. Its advantage at scale is GPU supply, capital and a
large pool shared by many customers. We will not out-procure that. Semafore wins on **long-lived
realtime sessions**:

- a session stays pinned to one replica for its whole life;
- media transport (WebRTC/TURN) and reconnection to the same session;
- conversation context that matches what the user actually heard;
- cost per useful session-minute.

This plan makes that wedge robust at scale. It does not chase general batch compute, training,
request-response functions, matching Modal's GPU supply, or a container runtime of our own.

## 2. What the evidence says today

| Area | Measured | Source |
|---|---|---|
| Warm TTFT overhead vs raw vLLM | 0.29 ms p50, 10.2 ms p99 (`serving_check=local`, L40S, concurrency 1, 110 pairs) | [Phase 2b](../verification/bench-phase2b-20261128.md) |
| Admission stages in-region | admission 10.9 ms + fence 6.4 ms p50; misses Plan 25 P8 (p50 <5 ms, p99 <15 ms) | Phase 2b |
| Echo recycle, hang-up → next admitted | 10.5 s p50; `device_baseline` 4.46 s is a regression of +2.5 s, cause unverified | Phase 2b |
| vLLM recycle | 65.4 s p50; vLLM startup 56.9 s (`--enforce-eager`); two unexplained ~2x outliers | Phase 2b |
| Deploy to ready | 164–282 s and 208 s, single samples; first weight upload ~22 min from a laptop | [Plan 28](28-deployment-recycle-economics.md) |
| Long-running stability | the one-hour GPU soak failed at ~23 min (1,383 s); cause unresolved | [attempt 6](../verification/gpu-attempt-06.md) |
| GPU concurrency | every GPU number is at concurrency 1 | Phase 2b |
| Faults (CPU pilot) | controller restart 0/40 lost but admission wait p50 30.7 s; worker kill and gateway restart 2/40 dropped; PostgreSQL failover 4/40 connect errors | [pilot](../verification/semafore-pilot-20261202.md) |
| Bursts (CPU pilot) | 40–68 s waits, set by new VMs booting (controller launch p50 45 s) | pilot |
| Admission spikes | untested; Plan 25 L2 has never run | [Plan 25](25-production-admission.md) |

Architecture facts this plan changes:
- Every admission is a PostgreSQL row-lock transaction (`pkg/directory/appdir/sessions.go`), and a
  waiting session is a waiter row. PostgreSQL is the single point of failure for new sessions.
- The controller fails over through its fenced lease (`fleet_run.go`); scaling pauses meanwhile.
- One dedicated VM per allocation; the agent drives `docker pull` / `docker create` (runc).
- ADR-117's worker-local serving check is built, but `--serving-check` defaults to `directory`.

## 3. Metrics and gates

Every change is judged on these. "Current" comes from §2. A gate is passed only by a hosted
measurement at the concurrency it claims, with sample counts and failed attempts kept.

| Metric | Current | Target | Kind |
|---|---|---|---|
| **North star:** useful session-minutes per GPU-hour | not measured | reported per app and capacity setting | Plan 28 |
| Warm waste: idle GPU-hours / all GPU-hours | not measured | reported; chosen per app from cost-vs-wait curves | Plan 28 R3 |
| Warm TTFT overhead p99 | 10.2 ms at c=1 | ≤15 ms at target load | proposed |
| Admission stage, in-region | ~17 ms p50 | p50 <5 ms, p99 <15 ms | Plan 25 P8 |
| Admission with PostgreSQL down (warm capacity) | fails | keeps admitting within leases | proposed (M5) |
| GPU release check (`device_baseline`) | 4.46 s | ≤0.5 s | proposed |
| vLLM-class recycle, hang-up → admittable | 65.4 s p50 | ≤10 s p50 if the snapshot spike passes | proposed |
| Cold start on a warm host | not measured | p95 ≤30 s for a 7–8B voice model | proposed |
| First weight delivery | ~22 min from a laptop | no laptop path; regional cache | Plan 28 D2/D3 |
| Continuous output | failed at ~23 min | 1 h, then 8 h, at declared concurrency | proposed |
| Concurrency | c=1 only | per app, the highest concurrency meeting its response targets | proposed |
| Burst | untested | 10× burst: admitted sessions keep cadence; new ones refused with reasons | Plan 25 P6 |
| Gateway restart | 2/40 dropped | 0 dropped with drain | proposed |
| Controller restart | admission p50 30.7 s | no admission impact for warm capacity | proposed |
| Bad GPU | not detected | out of service before a second bad session | proposed |
| Provider loss | not handled | new sessions placed elsewhere within a stated time | proposed |
| Bill vs provider invoice | not reconciled | stated gap, every line attributed or listed | Plan 28 §5 |

## 4. Order of development

The order follows one rule: **stabilize and measure before decentralizing.** Decentralizing a
scheduler for workloads that have not survived an hour at concurrency 1 optimizes the wrong layer.

| Milestone | Theme | Depends on |
|---|---|---|
| M0 | Measure the breaking points | — |
| M1 | Long-running stability and GPU health | M0 soak |
| M2 | Overload policy and graceful platform restarts | M0 L2 |
| M3 | Cold start: ready-means-streamable, weights, snapshot spike | M1 |
| M4 | Shared hosts, warm host pool and isolation | M3 snapshot verdict |
| M5 | Decentralized admission: worker-owned slots, quota leases, cells | M0 L2, M2 |
| M6 | Capacity supply and the edge | M4, M5 |
| M7 | Business-grade operation: billing, SLOs, customer visibility, safe rollouts | runs alongside from M2 |
| M8 | Large models across several GPUs | M4 |

M1, M2 and M7's local parts can run in parallel. M5 starts only after L2 shows where the central
path breaks; Plan 25's single-function admission still lands first and stays the fallback path.

**Engine track ([Plan 33](33-realtime-engines.md), [ADR-136](../adr/0136-first-party-realtime-engines.md),
agreed 2026-12-08).** First-party realtime engines run alongside M0–M3, in their own repository,
and do not change this order. They ship as ordinary black-box apps, so nothing here becomes
model-specific. Touch points: once Plan 33 E1 passes, the engine image is a voice workload for
the M1 soak and M3 cold-start lanes; Plan 33 E4 (warm-up, snapshot-safe startup) depends on M3's
ADR-130 and ADR-127 work; the through-Semafore benchmark arm (Plan 33 E0b) runs on an M0 stack.

### M0 — Measure the breaking points

**2026-12-08 local preparation update:** [Plans 24–28 build/proof order](pre-m0-backlog.md).
The freeze now reads `plan31_m0: true` from its config, carries it into the hashed suite
packet and gives H100 M0 invocations four hours. M0 bootstrap enables per-session Server-Timing
automatically; `inputs.benchmark` is no longer necessary just for timings. M0 row selection
refuses a legacy packet and execution requires `--keep`. Standard JSON/Markdown reports retain
hop distributions and coverage; L2 P8 refuses incomplete admission timing. Hosted proof is open.

**D6 preparation, 2026-12-08:** M0 also requires an explicit `topology.database` connection
budget alongside the non-burstable class. Bootstrap and each attached row verify actual
provider and per-service PostgreSQL settings before load. See the
[config and local evidence](../verification/plan25-d6-20261208.md). Rebuild and freshly freeze;
an old packet without this contract is refused for M0.

No new design. Fold these into the next combined paid campaign (Plan 28 §7), one release:

1. **Soak:** a continuous hour of cadenced model output at concurrency 1, then at the declared
   concurrency. Preserve the failure evidence (attempt 6 lost its final probe report).
2. **Concurrency curve:** for the echo, vLLM and one voice workload, 1/2/4/8 sessions per GPU
   where the app declares it, with TTFT, cadence and success at each step.
3. **Plan 25 L2:** non-burstable RDS, P1–P8, saturation ramp, 10× burst, in-load RDS failover and
   gateway kill.
4. **GPU cold start by step** (ADR-109 already records it): VM boot, enrollment, image, weights,
   engine start, health, gateway probe, each with p50/p95 and counts.
5. **Local, before the campaign:** the ADR-117 offline tests for rules 1–6, then flip
   `--serving-check` to `local` (its paid comparison already passed in Phase 2b).

Exit — every §3 row marked "not measured" or "untested" has a hosted number or a recorded
reason it could not be measured.

**Preparation status (2026-12-06, offline only; nothing hosted has run).** The user chose one
non-burstable RDS stack, one H100 in Stockholm, Haru-4B for voice (Moshi as fallback) and the
local serving check. M0 extends the existing pilot suite instead of adding a runner:
`staging_suite.ROWS["m0"]` is the original 18-workload pilot matrix plus every M0 measurement,
split into rows run in order on one kept stack: the first with `--run --keep` creates it, each
later one with `--attach --keep` reuses it with a fresh window. Splitting changes only which
invocation runs a workload, never what runs or for how long. An M0 packet (`plan31_m0: true`)
may run four hours per invocation instead of an H100's usual two (user 2026-12-06), so the
platform soak keeps its full two hours:

| Row | Workloads | M0 item |
| --- | --- | --- |
| `m0-pilot-a`, `m0-pilot-b` | the original pilot matrix (`STAGING`), in two halves | regression |
| `m0-admission` | R4 (CM-01..09) and `p25-l2` | 3 |
| `m0-resilience` | `rs-05-analytics-outage`, `rs-08-slow-reader` | regression |
| `m0-platform-soak` | `pl-12-soak`, the full two hours | regression |
| `m0-soak-1`, `m0-soak-declared` | `bench-llm-soak`, `m0-llm-soak-declared` (8) | 1 |
| `m0-gpu` | `m0-curve-echo`, `m0-curve-llm`, `m0-gpu-cold-start` | 2, 4 |
| `m0-voice` | `m0-curve-haru` | 2 |

- Soak evidence: the load client appends each finished session to `report.sessions.jsonl` as it
  ends; a soak that stops early writes `<observation>-progress.json` from it.
- `p25-l2`: ramp at C/4, C/2, C, 2C; 10x burst; RDS failover and gateway kill under load.
  Judged: P1 (capacity checks), P4 (lease counters do not grow), P5 (admission ≤ 2 s),
  P6 (every burst session served or typed-refused with Retry-After; RDS CPU peak ≤ 2x the
  capacity step), P7 (served after failover), P8 (admission stage p50 < 5 ms, p99 < 15 ms at C,
  from the gateway's Server-Timing). P2 and P3 keep their own workloads.
- `m0-gpu-cold-start`: three starts from zero workers, summarized per launch milestone and per
  replica cold-start phase from the directory's existing ledger (ADR-109).
- ADR-117: rule 5 got its refusal test, and `--serving-check` now defaults to `local`.
- Before any hosted M0 run: a fresh freeze with `plan31_m0: true`, `topology.database_class` (for example
  `db.m6i.large`), a current-agent H100 bake
  receipt (the M0 GPU rows refuse without one), and fresh cost approval. `m0-voice` also needs the
  Haru image built, digest-pinned and smoke-tested on an H100 (`apps/fixtures/haru-voice/README.md`).

### M1 — Long-running stability and GPU health

1. **Soak root cause.** Find why attempt 6 stopped. Add whatever evidence capture the M0 soak
   shows missing. Every abnormal session end needs a typed cause.
2. **GPU health** ([ADR-128](../adr/0128-gpu-health-and-host-quarantine.md)): NVML signals in the
   agent (Xid, ECC, throttling, retired pages, stuck contexts), automatic quarantine, a per-host
   record, and a release check that reads NVML directly instead of polling `nvidia-smi` three
   times per pass.
3. **Recycle tails.** Export per-pass baseline timing (Plan 28 R1), explain the +2.5–4.5 s
   regression and the two ~2x vLLM outliers.

Exit — soak passes 1 h then 8 h; `device_baseline` ≤0.5 s p50; every recycle above 1.5× p50 is
traced to a step; a fault-injected bad GPU is quarantined before its second session.

### M2 — Overload policy and graceful platform restarts

1. **Overload policy** ([ADR-129](../adr/0129-overload-protects-admitted-sessions.md)): admitted
   sessions are protected; new ones are shed with typed refusals; per-app and per-org rate
   limits at the gateway.
2. **Waiters in gateway memory.** Replace the waiter row per waiting session with in-memory
   queues and a per-app demand count pushed to the scaler each second. Database writes per
   admitted session ≤2.
3. **Gateway drain without drops.** A restarting gateway stops admitting, keeps relaying, and hands
   reconnects to a peer through resident reattach (ADR-077/078) before exiting.

Exit — 10× burst in L2 shape: admitted sessions keep cadence, refusals carry reasons and
`Retry-After`, database load stays flat; gateway restart drops 0 of 40.

### M3 — Cold start

1. **Ready means streamable** ([ADR-130](../adr/0130-ready-means-streamable.md)): an optional
   app-declared warm-up that must pass before a replica takes sessions, so a hot slot is
   genuinely hot.
2. **Weights:** finish Plan 28 D2/D3 — remote import and a regional content-addressed cache,
   parallel ranged reads onto local NVMe.
3. **GPU snapshot spike** ([ADR-127](../adr/0127-gpu-snapshot-restore.md), Plan 24 B5): desk
   study, then one time-boxed GPU spike (paid approval). Agent integration moves from the Docker
   CLI to containerd/runc directly, which checkpoint and restore need.
4. **Release check** from M1 removes ~4 s from every recycle.

Exit — snapshot go/no-go recorded with measured restore time, snapshot size and correctness on
vLLM plus one voice model; if go, vLLM recycle ≤10 s p50 in a hosted run.

### M4 — Shared hosts, warm host pool and isolation

[ADR-131](../adr/0131-shared-worker-hosts-and-isolation.md): an allocation becomes a container on
an enrolled host instead of a dedicated VM. That removes VM boot and enrollment from the session
path and lets snapshots be restored onto warm hosts. Tenants sharing a host need a stronger
sandbox (gVisor or Kata), GPU partitioning where it fits (MIG), noisy-neighbor limits and default-deny
egress (Plan 27). Size the warm host pool from Plan 28 R3 cost-vs-wait curves, not a fixed rule.

Exit — cold start on a warm host meets the §3 target; cross-tenant isolation tests run in CI; one
tenant's latency is measured while another runs at full load.

### M5 — Decentralized admission

[ADR-126](../adr/0126-worker-owned-slots-and-regional-cells.md), in three steps, each with its gate:

1. **Worker-owned slots.** The agent is the authority for its own free slots. Gateways keep a
   pushed cache of free slots, claim on the worker over the connection they already dial, and
   try a second candidate on refusal. Session rows reach PostgreSQL asynchronously through the
   outbox. Gate: with PostgreSQL stopped, warm admission continues and usage reconciles exactly
   once afterwards.
2. **Quota leases.** The control plane leases each gateway or cell a share of every org's limits.
   Gate: overshoot is bounded by the leased amount, never more.
3. **Regional cells.** Each region runs its own controller and placement state; the global plane
   keeps orgs, apps, revisions and billing. Gate: losing one region, or the home region, does
   not stop admission elsewhere.

### M6 — Capacity supply and the edge

1. **Supply:** more providers and regions behind ADR-104 adapters; automatic failover between
   placements; provider quota monitoring (the Nebius image quota of 5 and the Dec 4 permission
   denial were both found by hand); a reserved / on-demand / spot policy per placement.
2. **Edge:** TURN pools with health-based routing; client-chosen nearest edge (anycast or GeoDNS);
   resident reattach (ADR-077/078) proven on real networks.

Exit — losing a whole provider moves new sessions within a stated time; an edge or TURN failure
costs reconnects, not sessions.

### M7 — Business-grade operation

Runs alongside M2–M6.

1. **Billing:** price tables, provider invoice reconciliation, shared-cost allocation (Plan 28 §5).
2. **SLOs and on-call:** written targets from §3, error budgets, alerts, and a runbook for each
   fault the pilot exercised.
3. **Customer visibility:** moved to [Plan 32](32-replay-evals-observability.md) (2026-12-07):
   per-session timelines with cold start by step (ADR-109), live replay, simulated users and evals.
4. **Safe platform rollouts:** canary for gateways, agents and the controller with automatic
   rollback on SLO burn.

### M8 — Large models

Models spread across several GPUs or nodes (tensor or pipeline parallel), placed as one group:
all-or-nothing allocation, topology-aware placement (NVLink, same node, same fabric), group-level
recycle and health. World models and large voice models will need it. Needs its own ADR when
started.

## 5. Approvals and boundaries

- No paid AWS, Nebius or other provider run without fresh, exact approval. This plan grants none.
- No model-specific platform code; the black-box contract (ADR-056) holds. Integrated-tier
  features stay opt-in.
- Plan 28 owns the combined paid campaign; M0 adds windows to it rather than a second campaign.
- Plan 25 owns central admission hardening; ADR-126 builds on it and does not replace it until
  its own gates pass.

## 6. Decisions needed from the user

1. Agree the *proposed* targets in §3 before M0's results are judged.
2. Fresh approval for the M0 campaign windows (with Plan 28's).
3. Go/no-go on ADR-127 after the desk study, and approval for its GPU spike.
4. Whether M4 (shared hosts) ships before M5, or M5 first if L2 shows admission is the tighter
   limit. The default order above assumes M4 first.
