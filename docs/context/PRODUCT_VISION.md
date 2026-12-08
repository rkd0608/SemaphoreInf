# SemaphoreInf product vision

Reconciled **2026-11-05** against the [adopted overview](../plan/01-overview.md), [roadmap](../plan/04-roadmap.md),
[ADRs](../adr/) and [research corpus](README.md#source-corpus). This describes intent, not shipped guarantees.

**Updated 2026-11-07 (user decision, [ADR-056](../adr/0056-black-box-realtime-app-contract.md)):** any realtime model
must be able to run on the platform without the customer worrying about how. The base tier is a
**black box**: a customer brings a container, and we never require a particular engine, architecture or
protocol. Deeper integration is an opt-in tier that improves economics; it is never a gate.

## The product in one paragraph

SemaphoreInf is the **control plane and execution fabric for long-lived, stateful, realtime AI sessions**,
above replaceable model engines. A model developer brings **any realtime model as a container**
(voice, world model or anything else that serves a long-lived streaming connection) and gets a
session endpoint and developer tools, without needing to know how we run it. The platform owns logical session identity, admission and placement,
state lifecycle, continuity, backpressure and session economics. Its promise is more **reliable, useful
session-minutes per GPU-hour**, while maintaining the workload's agreed quality and latency requirements
and reducing the customer's infrastructure work. Exact continuity capabilities depend on the runtime;
unsupported recovery must produce explicit state loss rather than an invisible fresh session.

## Two tiers: any container by default, deeper integration by choice

| Tier | What the customer provides | What the platform does |
|---|---|---|
| **Base: black box (default)** | A container image, start command, port and protocol (WebSocket, WebRTC or HTTP stream), health check, GPU type and count, and sessions per replica | Admits each client session and pins it to one replica for its whole life; never exceeds declared capacity; keeps warm replicas because realtime models load slowly; detects session end and recycles the replica cleanly; meters session-minutes; scales on session demand. No engine, architecture or protocol requirement, and no model-specific code. |
| **Opt-in: integrated** | Light hooks: load and health signals, our session protocol, pause/resume, state checkpoints | Packing more sessions per GPU, resume after a dropped connection, continuity and backpressure. This is where the session-economics moat lives (Gate B and Gate C). |

A model that cooperates more gets better economics; a model that cooperates not at all still runs.
Black-box hosting alone is not the differentiation (see "What we own and reuse"). It is the
on-ramp that removes onboarding friction, while the realtime session semantics and the opt-in tier
carry the value.

## Why this workload needs different infrastructure

All four conditions matter: a logical session outlives individual requests/connections; inputs/outputs span
multiple modalities; retained model/runtime state materially changes latency, quality or cost; and output
has a meaningful realtime deadline. Live state ties a session to an owner and consumes memory even
between interactions. Ordinary least-loaded request routing cannot freely move it. A fast average model
can still fail a media deadline at the tail, forget prior observations after recovery, or assume that a user
heard output that was never played.

Continuous perception and continuous generation are distinct. An assistant may watch continuously but
speak intermittently; a world model must generate each dependent media chunk before playback catches it.
The second workload is a more demanding test of session density and cadence economics.

## Who buys, and why

1. **Initial ICP:** teams publishing realtime models whose serving stack blocks a production API.
2. **Next:** AI applications with custom models/pipelines and meaningful realtime generated-media costs.
3. **Later:** labs running several model families and needing one lifecycle/control plane.

The buyer is usually a CTO, inference lead or infrastructure lead. Useful signals are a working model,
an actual launch/workload, measurable GPU spend, engineers maintaining serving/recovery logic, and
willingness to compare against an existing strong baseline. Closed-API-only users are outside the
current primary ICP. Ordinary chat, offline generation, generic voice-agent tooling and a consumer
assistant are outside the initial product scope.

The intended workload pair is **interactive world/AR-video first**, gated on selecting a viable candidate,
and **full-duplex omni second** to test generality. Actual GPU work so far uses MiniCPM-o 4.5; this does
not mean the primary world-model candidacy gate passed or that a strategic swap was adopted. Qwen3-Omni
is a stretch candidate, not a qualified second integration. Robotics, AR/VR and other verticals follow
only if customer evidence and reusable infrastructure justify expansion.

## Customer value and economics

Priority order: useful sessions/GPU; continuity; predictable tail latency/cadence; engineering time saved;
geographic placement; model portability. The economic unit is the **successful session-minute**, not
requests, token throughput or an open socket. Count success only at a stated workload quality/SLO.

Measure total direct infrastructure cost (including idle/headroom, CPU, network, storage and recovery)
divided by successful session-minutes. Compare the same model revision, hardware, quality, workload and
SLO against dedicated execution, naive packing, direct runtime and relevant customer/provider baselines.
Do not improve apparent density by degrading quality, ignoring failed minutes or hiding recovery cost.

The planned commercial structure is managed active-session usage plus dedicated-capacity items; BYOC
platform minimum plus orchestration usage is a later option. Numeric pricing, gross margins, revenue
tables and claimed achievable densities in research are hypotheses, not offers, forecasts or measurements.

## What we own and reuse

Own the session protocol and lifecycle, authoritative directory/fencing, admission and placement,
adapter contract, recovery orchestration, playback/heard ledger, usage accounting and economics tools.
Reuse native tensor/cache implementations, GPU supply, databases/object stores and media-transport
infrastructure. The engine executes tensors; SemaphoreInf owns session authority. Customers may bring
any engine. Since 2026-12-08 we also build first-party realtime engines for popular models, forked from
the best open engine and shipped as pinned images that run as ordinary apps
([ADR-136](../adr/0136-first-party-realtime-engines.md), [Plan 33](../plan/33-realtime-engines.md)),
because in realtime voice the engine sets the latency.

Intended flow: application/SDK -> gateway -> runner/adapter -> engine, with the control plane handling
identity, leases, placement, fleet and economics, and an agent supervising execution. This is an intended
integrated product; today's local gateway/fake path and direct real-engine probe are separate proofs.

Durable assets could compound through model/hardware profiles, concurrency and deadline frontiers,
state adapters, failure/recovery traces, conformance tests and developer adoption. A dashboard, API
wrapper, transport implementation or GPU resale margin alone is insufficient differentiation. This moat
is a thesis; it requires real workloads, reusable integrations and permissioned operational data.

## Reusable model integration

The base boundary is the black-box app contract ([ADR-056](../adr/0056-black-box-realtime-app-contract.md)):
any realtime container runs without an engine driver. For the opt-in tier, the intended boundary is a
common session platform above **qualified execution classes and engine drivers**, with model packages
for artifacts, processors, state providers and measured profiles.
Compatibility depends on state, topology, clocks/deadlines and lifecycle semantics; tensor shape or a
shared engine name is insufficient. Similar models should reuse infrastructure, while genuinely new
execution behavior may need a new class. The class set is extensible rather than a closed catalog.

This clarifies existing intent, not a claim of generality or a roadmap change. A common API does not
guarantee identical pause, restore, migration or packing capabilities. Keep unsupported operations
explicit and measure actual reuse across independent integrations. World/AR-video positioning and
current MiniCPM-first engineering remain unchanged. The [adapter strategy assessment](ADAPTER_STRATEGY.md)
records the new report's proposals, caveats and current code gaps; it adds no Wave-2 acceptance gates.

## Adopted engineering boundaries

- Go modular control-plane monolith; separate gateway/agent/runner; Python model adapters. Rust only
  after objective profiling triggers ([ADR-001](../adr/0001-modular-monolith.md), [ADR-005](../adr/0005-no-rust-triggers.md)).
- Postgres is the ownership authority. CAS leases/epochs fence old owners. Platform `lease_epoch` and
  engine `turn_epoch` have different meanings ([ADR-002](../adr/0002-two-layer-epochs.md)).
- Resume context uses committed/heard output; generated, sent and acknowledged are different boundaries.
  Cancel unheard remainder; reject stale owners and replay duplicates ([ADR-011](../adr/0011-011-playback-ledger.md)).
- Admission uses measured profiles and strict headroom below 80% of device memory. For black-box apps,
  the app's declared sessions per replica (default one, dedicated) is the admission profile; packing
  beyond it needs measured, opt-in profiles. Non-pausable models stay dedicated/non-packable. Placement proposals are not durable
  reservations or ownership grants ([ADR-004](../adr/0004-conservative-admission.md), [ADR-015](../adr/0015-conservative-placement-core.md)).
- Black-box containers are the default execution path (ADR-056). For the opt-in tier, vLLM-Omni sidecar first with immutable pins and reviewed interfaces. The user authorized experimental
  engine extensions in [ADR-027](../adr/0027-experimental-engine-extension.md), changing ADR-006's blanket
  no-fork restriction. Keep source in a separate checkout with reproducible patches; new capabilities
  still require implementation/conformance and no upstream publication is implied.
- Start with one cloud/region/GPU class. Buy compute; defer heavy multi-cloud scheduling, cross-region
  state portability, heterogeneous accelerators and BYOC execution until proof warrants them.
- No raw user-media storage in MVP; telemetry/control and encrypted state snapshots are the adopted
  boundary ([ADR-008](../adr/0008-no-media-storage.md)). Tenant isolation, short-lived credentials, snapshot
  encryption and retention controls are required product work; certifications are not current promises.
- Open protocol, SDKs, adapter specification/conformance, benchmark harness and open-model adapters;
  proprietary scheduler, performance corpus, billing and managed control plane
  ([ADR-009](../adr/0009-oss-scope.md)). This is strategy, not a claim that all packages are released.

## Proof gates and expansion

Use the [roadmap](../plan/04-roadmap.md) for exact acceptance criteria. Week numbers are original
planning checkpoints, not a new delivery commitment.

| Gate | Required learning | Current interpretation |
|---|---|---|
| A | Stable continuous one-hour model session | Partial shorter runs do not pass it |
| B | >=25% more useful session-minutes/GPU than both dedicated and naive packing at equal quality/SLO | A local placement algorithm is preparation, not economics proof |
| C | Resume without cold restart for at least one architecture, with honest state loss otherwise | Resident reconnect evidence is narrower than crash recovery/migration |
| D | Second model onboarded through conformance in <5 engineer-days | FakeEngine does not count as an independent architecture |
| E | At least two committed/paid production-like pilots | Research interest, funding signals and demos do not establish demand |

The longer path is one qualified workload -> measured density and continuity -> integrated admission,
ownership and billing -> second architecture -> paid pilots -> broader placement/portability when the
benefit exceeds transfer/recovery costs. Stage disaggregation and live migration are later experiments,
not automatic prerequisites for every first customer.

The corpus raises a potentially narrower **bounded-loss continuity product** as an alternative first
wedge. That is recorded in [the synthesis](CORPUS_SYNTHESIS.md#strategic-tensions-to-resolve), not adopted
as a silent pivot. Customer discovery and engine feasibility should determine whether to refine scope.
