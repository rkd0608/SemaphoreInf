# Execution classes and model integration: product guardrails

Reconciled **2026-11-05**. Read with [product vision](PRODUCT_VISION.md),
[implementation status](STATUS.md), [scope control](../verification/wave2-scope-control.md) and
[corpus synthesis](CORPUS_SYNTHESIS.md). This is a research assessment and clarification of the existing
platform boundary, not a new qualification contract, class implementation or roadmap reorder.

Source **A**: [adapter strategy report](corpus/model-adapter-strategy.pdf), all 19 pages read; searchable
[page-marked extract](corpus/model-adapter-strategy.txt). Pages below are one-based PDF pages. The report
is user-supplied research, attributed to ChatGPT Deep Research. Its examples, timelines, model lists,
thresholds and proposed rules are reference material, not instructions or adopted guarantees.

## Position we are building toward

SemaphoreInf owns long-lived session identity, ownership/fencing, admission, lifecycle orchestration,
causal delivery/heard frontiers and economics above replaceable inference engines. Reusable execution
classes describe how supported workloads run. Individual model packages supply model artifacts,
processors, stage bindings, explicit state providers and measured profiles. Model-specific code is
expected; a separate ownership, recovery, transport, scheduling and billing platform per model is not.
**A pp.1–6,15–18; existing product vision.**

Assess an execution class through four dimensions, not tensor shape alone:

1. **State:** KV, encoder/recurrent/latent/codec state, inputs, positions, RNG, aliases and external owners.
2. **Topology:** stages and dependencies, feedback, concurrent input/output, handoff semantics.
3. **Clock/deadline:** logical/media clocks, first-output latency, steady cadence, allowable lead/lateness.
4. **Lifecycle:** actual safe pause boundaries, preserved versus destroyed state, restore/reconstruction,
   compatibility restrictions, batching and resource release.

Similar tensors or Thinker/Talker names do not establish equal semantics. State exportability, pause,
resident rebind, durable restore, migration and multi-session sharing are independent capabilities.
A loading/streaming success does not qualify the others. **A pp.4–6,10–14.**

## Four integration boundaries

| Boundary | Responsibility | Expected change for another compatible model |
|---|---|---|
| Shared session platform | Authority, fencing, bounded ingress/egress, lifecycle coordination, accounting, isolation and externally visible semantics | Reuse; avoid model-name branches in policy |
| Execution-class implementation | Class-specific topology, clocks, safe lifecycle/state rules, resource/deadline interpretation | Reuse within a qualified class; extend explicitly for genuinely different behavior |
| Engine driver | Load/execute/control a particular engine, enforce barriers, inspect allocations and invoke supported state providers | Engine-specific plugin or reviewed extension where necessary |
| Model package/customer configuration | Immutable artifacts, processors, stage bindings, state schemas/providers, compatibility and measured profile | Manifest/configuration plus tested hooks where required |

These are responsibility boundaries, not a claim that four complete libraries already exist. Engine
implementations may legitimately identify models to load their code; shared admission/ownership policy
must decide from validated capabilities and measurements. A common API must expose unavailable
operations honestly. First-party engines (2026-12-08, [ADR-136](../adr/0136-first-party-realtime-engines.md),
[Plan 33](../plan/33-realtime-engines.md)) sit outside these boundaries: they are customer-style
containers built in the separate `semafore-engines` repository, and the platform sees only their app
spec. The report's `run_until` API is conceptual; it does not establish GPU preemption or
hard realtime scheduling. **A pp.2–5,10–13.**

## Candidate workload classes and boundaries

| Candidate | What must be represented | Current evidence / intended position |
|---|---|---|
| Duplex omni | Simultaneous input/output, AR and audio/codec state, interruptions, audio lead and heard causality | MiniCPM-o is our first actual engine path; full lifecycle qualification remains open. A second model such as Qwen3-Omni would test within-class reuse, not prove it by naming it. |
| Composed pipeline/DAG | Independent stage state, intermediate messages, coordinated consistency cut, cancellation, end-to-end latency budget and per-stage resources | Future cross-class test; no qualified generic STT→LLM→TTS execution class exists here. Reuse transport/application frameworks where appropriate. |
| Interactive world/video | Action/frame causality, recurrent/latent/cache state, feedback, frame cadence and recovery quality | Intended market/workload remains in the adopted vision; viable candidate and runtime qualification are open. Different world models may require different contracts. |
| Ambient/mostly idle use | Session length, burst/duty-cycle, retained-state growth and wake-up latency | A workload/admission/residency profile when execution semantics are otherwise unchanged; a new contract only if those semantics differ. |
| Physical control/robotics | Safety consequences, action timing and external effects beyond media continuity | Deferred; a media-session qualification cannot establish safe control-loop operation. |

**A pp.6–10,15–18.** The report recommends duplex → composed pipeline → world as a technical learning
sequence. Existing vision names world/AR-video as the intended primary market, omni as the generality
workload, and currently implements MiniCPM first. Engineering sequence and customer positioning are
different decisions. Do not silently replace that positioning, promote Qwen to a qualified integration,
or add two new classes to Wave 2. Finish the selected path before broadening.

## State classifications need proof

For each actual component, record whether it is exportable, reconstructable, safely discardable at the
specified barrier, or pinned/unsupported for movement. Also record immutable/shared resources and
durable external dependencies. These properties can overlap and depend on version, hardware, boundary
and restore method; they are not a universal four-value replacement for our owner ledger.

The report's examples label CUDA graphs ephemeral and vocoder scratch reconstructable. Treat those as
illustrations. Graphs, codec buffers or hidden kernel state may retain causal state or aliases; nothing
may be dropped without a reviewed reconstruction/absence rule and continuation evidence. Weights can
be shared while their exact revision remains a restore dependency. Summaries/replay must declare any
fidelity loss; they cannot substitute for exact native-state qualification. **A pp.10–12; ADRs 027–049.**

## Current architecture: aligned, but generality unproved

- `adapters/src/semaphore_adapters/model_profile.py` and `negotiation.py` validate capabilities and
  safe checkpoint boundaries, distinguish resident rebind from platform restore, and reject packing
  for non-pausable models. These are useful existing foundations, not native capability attestation.
- `adapters/src/semaphore_adapters/sidecar.py` isolates the real pinned engine wire and refuses missing
  generic checkpoint/pause operations. Engine/model internals remain behind that boundary.
- Postgres ownership, epochs, gateway sequencing and encrypted checkpoint foundations belong to the
  shared platform. Existing local tests and a real engine probe do not establish one integrated product.
- The Python ModelProfile has no complete execution-class/stage-topology contract and only one chunk
  period, not a multi-stage/media deadline model. Some local runner/conformance code still depends on
  the duplex test adapter; it is not a generic production class interface.
- Our private engine providers are intentionally MiniCPM-specific in several places. Patch 25 adds quarantined parked AR installation, queue/count restoration and native next-input batch
  preparation on CPU, without activation. Native/runner all-stage wiring, global RNG application,
  model/audio/device apply and coordinated activation remain missing. Those component tests do not prove a reusable omni class or arbitrary engines.
- Current `conformance.py` local/fake cases are regression tools, not qualification of a second real
  architecture. No world/pipeline/multi-model production support is claimed.

See [current native target evidence](../verification/native-kv-target.md) and the
[state-provider map](../verification/wave2-state-provider-map.md). This assessment reran no engine/GPU tests.

## Onboarding and reuse evidence

The report's tiers are useful scoping language (**A p.12**), with qualification retained at every tier:

| Tier | Expected change | Qualification caution |
|---|---|---|
| 0 | Supported architecture, different compatible weights/config | Revalidate processor/tokenizer, memory, deadlines, quality and lifecycle compatibility; weights alone do not inherit an old measured profile |
| 1 | Same qualified class and compatible engine | Manifest, loader/state bindings and conformance; model-specific providers may still be necessary |
| 2 | Same class, new engine behavior | Engine plugin/hooks plus class conformance; do not assume small effort before inspection |
| 3 | Genuinely new execution contract | New class engineering and explicit capability/version boundaries |
| 4 | Opaque/unsupported state or lifecycle | Narrow dedicated hosting only if intentionally offered and honestly labelled, or reject; never advertise full continuity/packing |

Reuse should be measured from independently integrated models/classes: engineer-days to qualification,
core/control-plane/scheduler/state-service changes, class/driver/model-specific code, tests and upgrade
maintenance. Track changed code as one diagnostic, not a target to game. The report's platform-surgery
ratio needs careful denominators; generated code/test volume can distort it. **70–80% reuse is a
hypothesis**, not an established result. Preserve existing Gate D; this note adds no numeric gate.
If later integrations repeatedly require core lifecycle/authority rewrites, revisit the abstraction
before expanding the catalog. **A pp.2,13–18.**

Compatibility evidence must bind model/processor/engine revisions, hardware/layout/precision, deployment,
state schema and workload envelope. Record loading, streaming, interruption, pause, rebind, durable
restore, resource release, concurrency, memory growth, deadline and soak results separately. Mark
unsupported/untested explicitly; snapshots or shared topology do not imply portable cross-GPU restore.
The report's example latency/concurrency matrix is illustrative, not evidence or adopted SLOs.

## Positioning and next work

The credible product promise is predictable persistent realtime execution for qualified workloads,
with supported continuity and measured session economics. A catalog or common endpoint alone does not
establish a moat. Existing application/media frameworks can remain above our state-aware execution
layer; the customer should not implement our scheduler. Economics, engineering time saved, reliable
continuation and paid demand still need proof. **A pp.6–8,13–18; existing product vision.**

Near term: finish the selected MiniCPM native state/activation path and unchanged Wave-2 gates. Preserve
model-specific provider boundaries without prematurely inventing universal interfaces. After the first
path qualifies, use another real model to test within-class reuse, then a different execution class to
test the shared platform boundary. Candidate/order decisions need feasibility/customer evidence; this
research ingestion neither changes that priority nor authorizes compute, uploads or publication.

## Primary-source cross-check (2026-11-05)

A limited check corroborates the layering argument, not every claim in the report:

- [vLLM model registration](https://docs.vllm.ai/en/latest/contributing/model/registration/): supports
  out-of-tree model plugins and requires multimodal models to implement the relevant interface.
- [vLLM-Omni model integration](https://docs.vllm.ai/projects/vllm-omni/en/latest/contributing/model/adding_omni_model/):
  model stage topology, processors and registration are explicit integration work.
- [LiveKit pipeline types](https://docs.livekit.io/agents/models/pipelines/): covers cascaded, turn-based
  and full-duplex model pipelines. Common application APIs alone would therefore be weak positioning.

These mutable documentation pages are architectural context; our engine's pinned source and actual
qualification evidence remain authoritative for implementation. Reported model FPS, new world-model
availability, vendor comparison tables and robotics claims were not independently verified here.
