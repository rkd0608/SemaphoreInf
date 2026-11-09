# Product research synthesis and decision memory

Ingested **2026-11-04**, extended **2026-11-05**. Source IDs **D**, **B**, **M**, **A** and unchanged originals are indexed in
[README](README.md#source-corpus). References below use one-based PDF pages. All four reports were
read in full, including reference sections (D pp.18-19, B pp.28-29, M pp.31-33, A pp.18-19). Broad
external claims remain research; the adapter assessment records a limited primary-source check.
Proposals are not adopted instructions or measured results.

## The shared thesis

Persistent realtime inference is a session resource problem: resident state, ownership, multimodal clocks,
deadline-sensitive output and recovery make a session different from a stateless request. A platform
could own this abstraction above interchangeable engines, capture recurring usage and improve cost per
successful session-minute. It must prove a large economic, reliability or engineering-effort advantage
over strong alternatives. None of the reports supports a generic API wrapper as a durable company.

**Sources:** D pp.1-4,7-10; B pp.1-7; M pp.1-5,12-19,30-31.

## What each report contributes

| Source | Distinctive argument | Important content to retain |
|---|---|---|
| D | **Bounded-loss semantic continuity** may be the strongest initial wedge, narrower than a new execution cloud. | Separate observed/processed/generated/sent/ACKed/experienced timelines (pp.5-6); ledger + semantic checkpoint + replay (pp.7-10); fault/recall benchmarks (pp.11-13); low-migration instrumentation pilot (pp.14-15); purchasing-category and reuse kill criteria (pp.16-18). |
| B | **Persistent-state economics** supports a horizontal control plane/execution fabric with a narrow workload pair. | ICP/value hierarchy (pp.2-4); replaceable engines and moat (pp.5-7); session API, epochs, state tiers, backpressure, billing/security (pp.8-18); Gates A-E (pp.18-20); founder-led GTM, price sensitivity, OSS strategy (pp.21-25); failure modes and ordered experiments (pp.26-28). |
| M | **Elastic stateful execution** must beat incumbent economics and deadline behavior; world models are the frontier beachhead. | Taxonomy and continuous-generation distinction (pp.3-7); competitive boundaries and distribution (pp.8-12); committed state, typed memory, stage DAGs, clocks, fragmentation and p99 admission (pp.13-19); density/revenue sensitivities (pp.19-23); extreme-workload pilots and staged expansion (pp.24-28); stronger commercial/technical kill signals (pp.29-31). |
| A | **Execution-class contracts** keep model onboarding from becoming bespoke infrastructure services. | Four integration layers (pp.2-4); state/topology/clock/lifecycle contract (pp.4-6); candidate classes (pp.6-10); state categories/onboarding tiers (pp.10-12); conformance and measured reuse (pp.13-18). |

## Adapter report: reusable execution classes, not a bespoke platform per model

The full assessment and code evidence live in [ADAPTER_STRATEGY](ADAPTER_STRATEGY.md).

A argues for shared session infrastructure, execution-class modules, engine drivers and comparatively
thin model packages. Define a class by **state + topology + clocks/deadlines + lifecycle**, including safe
pause boundaries, restore/reconstruction, compatibility and batching. Similar KV tensors or stage names
alone do not establish compatibility. Individual codecs/processors can remain model-specific without
requiring model-specific ownership, metering and lifecycle platforms. **A pp.1-6,10-12,15-18.**

Keep exportable, reconstructable, discardable and pinned state explicit and tested. The examples of
CUDA graphs as ephemeral and vocoder scratch as reconstructable are not generic safety rules. Qualify
separate capabilities against immutable revisions, hardware and workload envelopes; report partial or
unsupported recovery honestly. A model that loads has not passed pause, restore, release, deadlines,
sharing or long-session gates. **A pp.10-14.**

Use onboarding tiers: compatible weights/config; same-class model package; engine plugin; new class
engineering; opaque lifecycle requiring a narrower offering or rejection. Even a weight-only change
needs profile/processor/quality validation. Measure engineer-days, core changes, provider code and
maintenance across real integrations. Neither 70-80% reuse nor near-zero platform surgery has been
proved. **A pp.2,12-18.**

A recommends duplex omni → composed pipeline → interactive world as an abstraction test. Existing
strategy still positions world/AR-video as the intended primary market and currently builds MiniCPM
first; this report does not reorder that roadmap or add new Wave-2 gates. Ambient use is usually a duty/
residency profile; physical control remains deferred. A second omni model tests within-class reuse;
a composed pipeline or world model tests cross-class reuse. The class map is extensible, not closed.
**A pp.6-10,14-18.**

Current capability-driven profiles and engine isolation align with that direction, but no generic
qualified class registry, complete multi-stage deadline contract or cross-model lifecycle proof exists.
The commercial thesis stays state-aware execution, continuity and useful session economics; a model
catalog/common API is insufficient. Finish the selected lifecycle path before expanding the class
library. **A pp.6-8,13-18; current repository assessment.**

## Customer problem and discovery

The economics-led buyer has a model working in the lab, a near-term external launch, real infrastructure
costs and an engineer already solving serving/performance. Target model companies, generated-media
apps and realtime video/avatar/game teams with a concrete baseline. Avoid demo-only adoption or a
large model gallery without traffic. Voice is commercially active but crowded; robotics/AR/VR expansion
has weaker initial demand evidence and more specialized requirements. **B pp.3-4,19-21; M pp.6-7,23-25.**

The continuity-led buyer has valuable sessions typically longer than ten minutes, costly state-loss
incidents and custom recovery logic. Silent forgetting can be more damaging than visible connection
failure. Candidate segments include long voice/video agents, continuous copilots, worlds and teleoperation;
this broader list is D's research proposal, not a replacement for the adopted ICP. **D pp.5-7,14.**

Ask for concrete evidence: recent failure incidents, session lengths, true state lost, consequence of a
restart, operator effort, GPU bill, successful minutes, current concurrency/quality, baseline SLOs and
willingness to instrument a real workload. Separate the value of cheaper execution from the value of
preserved context. An interesting technology discussion or investor funding signal is not purchasing intent.

Suggested experiments: reproduce the customer's baseline; instrument one workload; agree success and
commercial terms before optimizing; inject faults in staging; compare quality/SLO, recovery and total cost;
ask for paid recurring traffic. D proposes a two-week mirror/instrumentation-first pilot without replacing
inference. M proposes one model/configuration/region and a contingent production commitment. The
reports' outreach messages are examples only; no outreach has been authorized by ingesting them.
**D pp.13-15; B pp.19-22,28; M pp.24-26.**

## Architecture lessons to carry forward

- **Own session semantics; reuse execution and transport.** Durable identity outlives a socket or GPU.
  Versioned ownership fences ghost runners. Make models/engines replaceable. An engine fork creates a
  maintenance trap. **D pp.7-10; B pp.6-14,25; M pp.13-16.**
- **There are multiple consistency boundaries.** Model-observed input, speculative state, generated
  output, delivery, playback ACK and committed history are not equivalent. Recovery uses a coherent
  committed boundary; replay must not duplicate external actions. ACKs are protocol evidence of playback,
  not proof of human perception. **D pp.5,7-11; B pp.10-13,16-17; M pp.13,15-16.**
- **Recovery has several fidelity/cost levels.** Full event replay is portable but expensive; semantic
  checkpoint + tail replay trades reconstruction/fidelity against portability; native state restore can
  be fast but is highly runtime-specific. Do not describe a summary-based recovery as exact KV restoration.
  Native caches may be only part of the state: latents, recurrent tensors, audio codec, positions, RNG,
  pending input/actions and pipeline state can also matter. **D pp.8-10; B pp.10,15-16; M pp.15-17.**
- **State is a resource with metadata.** Track bytes/growth, consistency generation, commit boundary,
  recompute source, serialization, residency tier, deadline to next use and model/stage owner. Hot GPU,
  host RAM and NVMe/object tiers have different restore costs. Do not assume serializability or that
  memory offload preserves quality/cadence. **B pp.10-11,15-16; M pp.14-17.**
- **Backpressure protects time and cost.** Bound ingress/egress, speculative media lead and fleet admission.
  Too slow causes underrun; too far ahead wastes work and delays steering. Coalesce replaceable controls
  while preserving ordered meaningful ones. Refuse overload before degrading existing sessions.
  **B pp.11-13; M pp.16-18.**
- **Profile distributions, not averages.** Measure memory/state growth and p95/p99 deadline performance,
  including fragmentation, staging capacity, mixed load and quality after compression. Sticky placement
  is the starting point; move only if savings exceed checkpoint/transfer/restore and quality risk.
  Stage disaggregation needs a measured bottleneck, not an assumed universal gain.
  **B pp.15-18; M pp.14-18,26-28.**
- **Observability and billing are session-level.** Capture lifecycle + interaction traces, cadence misses,
  state bytes, restore cost, resumed/lost sessions, stale epochs, idle cost and regeneration waste. The
  console's core view is Session Economics. Protect tenant state and model artifacts with explicit
  isolation/encryption/retention controls; research is not compliance certification.
  **B pp.9,13-18; M pp.18-19,25,27.**

## Benchmarks and thresholds: keep their status explicit

The adopted roadmap's Gates A-E are summarized in [PRODUCT_VISION](PRODUCT_VISION.md#proof-gates-and-expansion).
The additional thresholds below are **research proposals, not new project acceptance criteria**.

| Report proposal | Proposed threshold / comparison | Why it matters |
|---|---|---|
| D continuity benchmark, p.11 | <5 s recovery; <1 s timeline loss; >98% semantic recovery accuracy; 100% ACK consistency; zero duplicate actions; <10% p95 overhead; >99% automatic recovery | Tests semantic integrity, rather than a reopened connection |
| D endurance, pp.11-13 | 5 min -> 30 min -> 2 h -> 8 h; random transport/worker/provider/cache/region faults; ask about pre-fault events against uninterrupted control | Short demos conceal long-session drift; region/provider support is not assumed |
| B pilot harness, pp.18-20 | >99% controlled 60-minute completion; zero stale/duplicate events; <1% p99 cadence miss rate as phrased by report; <2% unbounded memory growth after stabilization; <0.1% billing error | Each metric still needs a precise workload, denominator and measurement window |
| M reuse, p.28 | 70-80% infrastructure reuse across first three architectures | Tests whether this is a platform or bespoke services |
| M commercial/technical tests, pp.29-31 | Approximately 2x better cost/SLO-compliant minute or density; three independent real workloads; paid traffic | Stronger investment-conviction bar than the adopted >=25% Gate B |

Always benchmark at equal model revision, quality and SLO against customer implementation, direct
vLLM-Omni/strong open runtime and a relevant managed alternative. D also proposes DIY LiveKit + model
provider + Redis/Postgres as a continuity baseline. Fault tests need ground-truth timestamped events,
interruptions, action deduplication and post-failure recall. Report missing capabilities and explicit state
loss instead of silently substituting a restart. **D pp.11-13; B pp.18-20,28; M pp.24-26,29-31.**

## Economics, market and defensibility

There is no established standalone TAM in these reports. Broad AI inference spending, realtime customer
stories, funding and vendor announcements are adjacent signals, not market size or PMF. Reported latency,
scale, pricing, valuations and revenue are dated/vendor-attributed claims. Absence of a public migration
feature does not establish its absence inside a competitor. **D pp.2-6,16-18; B pp.5-7,25-26; M pp.1-2,6-12.**

Competitive roles to remember as hypotheses for verification: fal combines generative-media serving and
distribution; Reactor directly targets world models; Modal supplies broad programmable compute and can
add session primitives; LiveKit owns media/application integration; vLLM-Omni commoditizes engine
features; NVIDIA and hyperscalers own hardware, optimized runtimes and distribution. They may be supply,
integration partners and competitors simultaneously. A provider-neutral design alone does not prove that
customers need cross-cloud mobility. **B pp.5-7,25; M pp.8-12,18-19.**

Economics sensitivities are arithmetic, not capacity proof:

`required price / successful minute = direct cost per GPU-hour / (successful minutes per GPU-hour * (1 - target gross margin))`

Include utilization, failures, headroom, idle time, recovery, CPU, network and storage in the appropriate
numerator/denominator. B's H100 example assumes $4.50/hour, 25% direct overhead, 70% sellable utilization
and 70% gross margin: roughly $0.446/min at one session/GPU or $0.112 at four. Its revenue example uses
500 average paid concurrent sessions at $0.15/min and is explicitly a thought experiment; do not combine
its full-occupancy expense estimate with the 70% sellable-utilization price model without reconciliation.
M's B200 illustration uses $7.99/hour and 60% **compute-only** margin and excludes non-GPU costs; it is
not comparable to B's fully specified overhead/utilization example. Neither establishes achievable density
or actual provider costs. **B pp.22-24; M pp.19-22.**

D proposes testing $2K-$10K monthly platform fees, $0.005-$0.05/session-minute or a 10-30% reliability
premium. B favors active usage and later BYOC; M explores reserved concurrency, capacity and enterprise
options. These are alternative pricing experiments, not simultaneous adopted plans or willingness-to-pay
evidence. **D p.15; B pp.22-25; M pp.19-22.**

Possible moat: a reusable adapter/recovery corpus plus model/hardware performance profiles, failure
benchmarks and production traces improves admission, checkpoint policy and speculative lead; better
economics/reliability attracts more workloads and integrations. It depends on real volume, repeatability
and lawful/customer-permitted data use. Traces do not automatically become proprietary model-training
data. Open protocol/SDK/benchmark/conformance can build trust while managed optimization remains
commercial. **D pp.15-17; B pp.6-7,24-25; M pp.22-24,28.**

## Strategic tensions to resolve

| Tension | Research positions | Current boundary / unresolved choice |
|---|---|---|
| First wedge | D: bounded-loss semantic continuity; B/M: full session execution economics | Adopted plan is execution fabric with continuity. Test costly failure demand alongside density; narrowing the product requires a decision, not silent scope drift. |
| Exact versus reconstructed state | D: semantic checkpoints + replay first; B/M: native state management and later mobility | Current binding has no complete export/import. Semantic reconstruction may be a different useful product but cannot satisfy exact engine-state qualification by renaming it. |
| Media provenance | D p.10 proposes source video segments/frame evidence | ADR-008 excludes raw user-media storage. Source-media retention/provenance needs a deliberate privacy/retention/scope decision; do not start storing media. |
| Initial customer | D includes long voice/assistant sessions and even provider-backed continuity; B/M prioritize BYOM world/video teams | Existing anti-ICP excludes closed-API-only users. A continuity-layer pivot could change that; it is not currently adopted. |
| Primary/secondary architecture | B: world model + omni; M: world model + video/avatar | Existing plan chooses world + omni. Actual MiniCPM tests are not world-model proof; candidate/fallback decision remains visible. |
| Success bar | B/adopted Gate B: >=25%; M: roughly 2x for strong investment conviction | Preserve both meanings. Passing an internal engineering gate does not establish competitive defensibility. |
| Deployment breadth | Reports discuss BYOC, cross-cloud, stage-specific pools and diverse accelerators | Adopted MVP is narrower. Expand only after qualification, measured benefit and actual demand. |
| Timeline | B: 24-week gates; M: 60-day program; D: rapid instrumentation pilot | These are research plans, not cumulative schedules or commitments. Engine feasibility and evidence drive sequencing. |

## Falsification and decisions ahead

D's proposed kill signals include fewer than 5 of 20 serious teams reporting a costly recent state failure,
fewer than 3 allowing instrumentation, no meaningful paid conversion after success, <98% controlled
semantic fidelity, persistent >15% p95 overhead, bespoke second-runtime rebuilds or customers preferring
restart. It also proposes >70% reuse for later customers. **D pp.16-18.**

M proposes reassessing if two or more major signals persist after 60-90 days: no meaningful economic
advantage, fewer than three real independent workloads, distribution/capacity dominating technical buying,
little benefit from preserved state, unsafe packing, extensive per-model bespoke work or no paid traffic.
The exact timing/count rules are research suggestions; the adopted gate responses remain in the roadmap.
**M pp.28-31.**

Near-term questions to answer with evidence:

1. Which customer problem is expensive enough to buy now: stranded compute, session-state loss or
   engineering effort? What baseline and paid conversion would demonstrate this?
2. Can the supported engine expose the state/pause/instrumentation contract without a maintained fork?
   If not, what narrower guarantee or alternate engine/model is worth supporting explicitly?
3. Which world model is viable, and can a second architecture reuse the same contract with little effort?
4. Can safe packing improve total cost at equal quality/tail SLO, including recovery and fragmentation?
5. Is a semantic-checkpoint path useful under the no-raw-media MVP policy, and how would bounded loss
   and fidelity be measured without implying exact context preservation?

These questions connect research to the [current evidence and dependencies](STATUS.md). Ingestion itself
does not answer them, adopt a pivot, pass a gate or authorize new paid execution.

## Primary-source competitive check — 2026-11-08

During the user's product-vision/scalability discussion, Modal's current public documentation
was checked directly. [Sticky Sessions](https://modal.com/docs/guide/sticky-sessions) documents
strong container affinity, WebSocket reconnect routing, container retention while a session is
active (bounded by maximum runtime), capacity limits per container, queued session creation and
autoscaling driven by active session count. [Scaling out](https://modal.com/docs/guide/scale)
documents warm/buffer containers, limits and scale-down controls. These are documented provider
capabilities, not independently benchmarked behavior or evidence of GPU model-state recovery.
No release date, comparative reliability, cost advantage or performance ranking was verified.

Implication: basic affinity, session-count scaling and warm pools cannot by themselves establish
SemaphoreInf's differentiation from Modal. The accepted vision already treats black-box hosting
as the on-ramp and measured useful-session economics/optional continuity as the potential moat.
Whether workload-specific operations, measured concurrency and optional state integration improve
customer cost/latency/reliability enough to buy remains a hypothesis requiring a customer baseline.
This check does not change plan 12, resume paused engine work, prove a competitive advantage or
authorize new infrastructure spending.
