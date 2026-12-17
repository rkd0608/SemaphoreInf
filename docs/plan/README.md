# SemaphoreInf — Persistent-State Session Cloud

**Product:** Bring us a stateful realtime model. We turn it into a production session endpoint
and maximize the number of **reliable session-minutes you can serve per GPU**.

**One-line thesis:** Sell session orchestration *above* the engine layer. Engines (vLLM-Omni first)
execute tensors; we own session identity, placement, state lifecycle, continuity, backpressure,
and metering. The unit of value is the **successful session-minute**, not requests-per-second.

*Original plan artifact · consolidated 2026-11-03. Execution has since advanced; the original
status below is historical. See [shared project memory](../context/README.md) and the
[dated evidence snapshot](../context/STATUS.md) for current implementation and qualification limits.*

---

## Document index

| # | Document | Contents |
|---|---|---|
| 01 | [overview](./01-overview.md) | Thesis, workload definition, ICP, moat, unit economics, pricing, GTM, team, OSS strategy |
| 02 | [architecture](./02-architecture.md) | Components & contracts, epochs/clocks, session state machine, golden flows, data model, adapter spec, provider broker, vLLM-Omni binding |
| 03 | [decisions](./03-decisions.md) | Locked decisions D1–D14, ADR index, naming |
| 04 | [roadmap](./04-roadmap.md) | Week-0 validation sprint, 24-week phased build, Gates A–E, fleet/budget ramp, launch plan |
| 05 | [testing](./05-testing.md) | Core invariants, test pyramid, chaos catalog (30 scenarios), adapter conformance suite, perf budgets, benchmark thresholds |
| 06 | [reliability](./06-reliability.md) | Fault-tolerance principles, full failure-mode table, honest "not solved in MVP" list, SLOs/alerts/runbooks |
| 07 | [open-questions](./07-open-questions-week0.md) | Assumption registry, risk register, remaining open decisions, week-0 actionable checklist, interview script |
| 08 | [agent-workforce](./08-agent-workforce.md) | Agent roster (waves), coordination rules, tech-hygiene rulebook, PR gates, spawn-brief template |
| 09 | [engine and platform scale](./09-engine-and-platform-scale.md) | Engine-extension ownership, barrier/state design, durability/privacy limits, measured density and staged fleet qualification |
| 10 | [general platform (Qwen)](./10-general-platform-qwen.md) | Superseded model-specific direction; M1–M3 pieces reused by plan 11 |
| 11 | [black-box app platform](./11-black-box-app-platform.md) | Base tier (ADR-056): app spec, replicas, gateway, pools, B5 GPU proof |
| 12 | [scoped roadmap](./12-scoped-roadmap.md) | Current: S1–S5 task cards (build / prove / out of scope / budget / stop rule) and anti-drift rules |
| 13 | [execution cards](./13-execution-handover-20261108.md) | Detailed S3 onboarding, S4 fleet, and S5 pilot acceptance cards |
| 14 | [pilot readiness](./14-s5-pilot-readiness.md) | Internal rehearsal, local evidence, and external pilot inputs |
| 15 | [web console and live logs](./15-web-console-and-live-logs.md) | Proposed local console, durable log streaming, usage statements, and hosted access |
| 16 | [production backend](./16-production-backend.md) | Organization access, secrets, deployment and operations, multi-tenant scale, and GPU provisioning |
| 17 | [owned GPU workers](./17-owned-gpu-workers.md) | Proposed isolated worker lifecycle, hosted session grants, exact release readiness, qualification gates, and Reactor gap review |
| 18 | [master platform blueprint](./18-platform-blueprint.md) | Canonical build and verification checklist for the CLI, control plane, GPU workers, transports, continuity, and release |
| 18 testing | [Testing 18](./testing-18.md) | Staging inputs, frozen end-to-end stress scenarios, session records, and recordings |
| 19 | [web console](./19-web-console.md) | Console features, metric definitions, how it uses the organization API, and the backend gaps it exposes |
| 20 | [local end to end](./20-local-end-to-end.md) | Observe the whole platform locally, then on AWS staging, with one report shape |
| 21 | [hosted product experience](./21-hosted-product-experience.md) | CLI first, a live console, a real voice model on a cheaper GPU, and the demo they build toward |
| 22 | [MVP backend and providers](./22-mvp-backend-and-providers.md) | Real console data (event outbox, ClickHouse, live stream, cost), GPUs on AWS and Nebius behind adapters, secrets, drain and replace |
| 23 | [performance benchmark](./23-performance-benchmark.md) | Comparative benchmark: orchestration-overhead-as-a-delta (proxying, cold start, recycle, TTFT/tokens-s, economics) vs Modal/Replicate/Baseten; fairness rules and Stockholm topology |
| 24 | [session path and recycle](./24-session-path-and-recycle.md) | From Phase 1/2 data: cut the ~62 ms TTFT session-setup overhead (worker per-request control-plane call, per-session mTLS dial, admission round trips) and diagnose/shorten the ~61 s vLLM recycle; artifact delivery off the Mac; GPU checkpoint/restore spike |
| 24a | [LiveKit/Pipecat study](./24a-oss-study-livekit-pipecat.md) | What LiveKit (local token checks, per-worker long-lived connections, worker-local admission, forkserver warm pool) and Pipecat (self-hosted voice app, metric naming) change in plan 24 |
| 25 | [production admission](./25-production-admission.md) | Proposed: admission that stays correct and available under pressure (no over-admission, single-use grants, fair line, liveness never starved, lock and failover bounds, overload shedding) and reaches 1 round trip via a versioned PL/pgSQL function; safety harness and D2–D4 before the function |
| 26 | [MVP readiness and developer journey](./26-developer-journey.md) | Accepted direction: MVP tracks M1-M5 (journey, reliability, security, time to endpoint, real model); M1 is five commands from nothing to a live endpoint, modeled on Reactor and Modal (installer and upgrade, no flags, one deploy, starters, connect, quickstart as a test) |
| 27 | [private worker networking](./27-private-worker-networking.md) | CORE-02d design note (2026-11-29): site-to-site VPN vs workers dialing out to gateways vs gateways inside Nebius; recommends worker dial-out as the target, with Q-009 and default-deny egress first |
| 28 | [deployment, recycle and economics](./28-deployment-recycle-economics.md) | Agreed 2026-11-29: general artifact delivery/cache and cleanup improvements, cost-versus-waiting experiments, then one combined paid campaign for accumulated changes |
| 29 | [managed deployment and agent runtime design](./29-managed-deployment-and-agent-runtime-design.md) | [Local supplied-digest deployment slice](./29-deployment-operation-contract.md#local-supplied-digest-slice), [remote build execution decision](../adr/0124-remote-build-execution.md) and [Sema Agent Runtime/SDK design](./29-agent-runtime-contract.md). Remote build, delivery and hosted rollout remain open. SDK implementation moved to plan 30. |
| 30 | [Semafore Runtime SDK](./30-semafore-runtime-sdk.md) | Accepted 2026-12-04: Rust-core agent runtime ([ADR-125](../adr/0125-rust-core-for-semafore-runtime-sdk.md)), Python first and TypeScript next. Two-plane kernel (session reducer + dynamic stream graph with feedback loops), fast/slow reasoning, interruptions, context, tools. S1 kernel and text/synthetic-vision slice under `sdk/`. |
| 31 | [scale and robustness](./31-scale-and-robustness.md) | Direction agreed 2026-12-05: compete with Modal on long-lived realtime sessions. Strict metric gates; order M0 measure (soak, concurrency, Plan 25 L2) → M1 stability and GPU health → M2 overload policy → M3 cold start (warm-up, weights, GPU snapshot restore) → M4 shared hosts and isolation → M5 worker-owned slots and cells → M6 supply and edge → M7 billing/SLOs/rollouts → M8 multi-GPU. ADR-126–131. Nothing built yet. |
| 32 | [Session replay, simulated users, evals and observability](./32-replay-evals-observability.md) | Direction agreed 2026-12-07: one session recording (ADR-132) for customer observability (OpenTelemetry, merged console timeline, OTLP export; ADR-135), live replay against real models as recorded or forked at turn N (ADR-133), simulated users with separate judges (ADR-134) and evals with a deploy gate. Order R0 contract → R1 recorder → R2 storage → R3 observability → R4 live replay → R5 simulated users → R6 evals. Nothing built yet. |
| 33 | [first-party realtime engines](./33-realtime-engines.md) | Direction agreed 2026-12-08: our own engines as product ([ADR-136](../adr/0136-first-party-realtime-engines.md)), forked from the best open engine, in the separate `semafore-engines` repo and shipped as pinned images that run as ordinary apps. Qwen3-TTS first against Pipeshift's published H100 benchmark: E0 baseline (reproduce the method, then through Semafore) → E1 beat Nari → E2 <100 ms p95 at 40 req/s → E3 Pipeshift parity → E4 platform integration; then STT, full duplex, world models. Runs alongside Plan 31 M0–M3. Nothing built yet. |
| 34 | [operated provider extensions](./34-provider-neutral-gpu-provisioning.md) | Shared registry/readiness/diagnostics and EC2/Nebius/Scaleway/DigitalOcean source; hosted qualification remains separate. Crusoe read-only foundation added Dec12. |
| 35 | [provider hosts and workload allocations](./35-provider-hosts-and-workload-allocations.md) | User-authorized generic whole-host/workload separation for larger GPU VMs; durable assignments, multi-device execution and same-organization packing remain to build and qualify. |
| 36 | [customer GPUs and on-premises deployment](./36-customer-gpu-and-onprem-deployment.md) | Planning: hosted management of customer-owned GPUs first, both hosted and customer-local inference routes per customer, then full on-premises distribution; staged dependencies, qualification gates and customer intake. No implementation or GPU authorization. |
| 37 | [Instant Start: an owned cold-start system](./37-instant-start.md) | Proposed 2026-12-16, not adopted: start tiers T4 hot → T0 no host with per-tier first-useful-output targets; owned quiesce detection, snapshot shrinking, access-ordered GPU restore, Park (GPU memory paged to host RAM), weight plane, compile cache and tier scheduler on open primitives (cuda-checkpoint, CRIU or gVisor). Gates G0–G7; nothing built, no paid run authorized. |
| 38 | [Multi-GPU replicas as a first-class shape](./38-multi-gpu-first-class.md) | Adopted 2026-12-16 (M1, M2 preflight, M3 and M4 done locally; host image pins open; M5 next): 8-GPU hosts, 1/2/4/8-GPU sets per replica placed all-or-nothing by topology, declared count with default 1, multi-node later. Audit: data model and quotas handle N; prepared worker, supply, images (no fabric manager/NCCL), preflight, placement, device health and harness are single-GPU or unsafe. M1–M5 local, M6 paid qualification. |
| 39 | [Open model releases as hosted realtime endpoints](./39-open-model-releases.md) | Adopted 2026-12-17 (R0 started) with the user's decisions: new open releases list as preview (reference code or stock engine, cost-plus) with endpoint, playground, benchmarks and dedicated deploy; realtime speech first (Qwen3-Omni, then PersonaPlex). `/v1/realtime?model=` is a payload-blind front door onto app sessions with an in-container OpenAI-subset adapter, per-second billing, caller-pays admission. Blocked by metering (60x), CUDA/driver, 48 GiB weight cap, multi-GPU qualification. R0–R6 local, R7–R8 paid/prod. |

## Original planning status (historical, 2026-11-03)

- **Design + decisions: locked.** D1–D14 decided (03). Remaining "open" items are *week-0
  validation tasks*, not design gaps (07).
- **Execution: not started.** Repo bootstrap, protocol v0, adapter skeletons require switching
  out of plan mode into a build agent.
- **First actionable unit: Week-0 Validation Sprint** — model candidacy, provider quotes,
  infra skeleton, GTM pipeline (07 §4, 04 §Phase-0).

## Top risks (kill-criteria attached — see 04 §Gates)

| # | Risk | Detection | Kill / mitigation |
|---|---|---|---|
| R1 | No open world/AR-video model passes candidacy for the world-model path (week 0) | Track A of week-0 sprint | Planned fallback: swap primary/secondary (omni becomes primary; world model becomes Gate-D-class stretch). Documented, not silent. |
| R2 | Concurrency economics < 25% over dedicated-runner baseline | Gate B (week 12) | Do not build scheduler-heavy multi-cloud. Reassess thesis per corpus kill criterion. |
| R3 | Per-model adapter cost turns platform into consulting | Gate D (week 20): second model < 5 eng-days forced through conformance suite | Suite-first integration; no bespoke paths. |
| R4 | Category absorbed (Modal/fal/Reactor/hyperscalers) | Weekly competitive scan + Gate E pull | Benchmark-as-distribution; own the session-economics data. |
| R5 | vLLM-Omni API velocity breaks adapter each release | Conformance suite on every engine bump (GPU CI) | Binding contract ADR-006: documented surfaces only, pinned images, capability-negotiated behavior, no fork. |

## How we keep ourselves honest while executing

1. **Weekly gate review** against the roadmap's exit criteria — evidence from the bench harness, not vibes (04 §Self-check).
2. **Every architectural change gets an ADR** before code lands (03 §ADR index).
3. **Every perf change is measured** against a written budget with CI enforcement (05 §6).
4. **Every new failure mode discovered in prod** becomes a fault-table row + chaos test before the fix ships (05 §4).
5. **Kill criteria are pre-agreed.** Gate fails ⇒ documented action, not hopeful patching (04 §Gates).
