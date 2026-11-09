# ADR-055 — Model-neutral session state-provider contract

Status: **Proposed** (draft, 2026-11-06). Code: `adapters/src/semaphore_adapters/state_contract.py`,
`state_tiers.py`, `state_conformance.py`, reference plant `reference_state_model.py`;
tests `adapters/tests/test_state_contract.py`. No engine, profile or capability flag changes.

## Context

The product promise is "bring a supported model, get a persistent realtime session endpoint"
([product vision](../context/PRODUCT_VISION.md), [adapter strategy](../context/ADAPTER_STRATEGY.md)).
Wave 2 has proved most of the state lifecycle on one architecture: on exact H100 hardware it settles,
captures all three MiniCPM-o components and resumes ([campaign log](../verification/wave2-campaign-20261106.md)).
Most of that code lives in model-specific engine patches. Without a shared contract, each new
architecture would repeat the same discovery cost, and Gate D (a second model in fewer than 5
engineer-days) would fail.

The campaign also produced generic rules that held for the real model:

1. A paused boundary may not be a capture point yet (an open model turn). The correct answer is a
   **reversible "not ready"**. A live client keeps streaming (silence) until the model closes its turn.
2. **Settlement** (deferred host work committed before capture) must mark the session uncertain before
   it runs, and stay uncertain on failure until process retirement.
3. **Capture is read-only.** Size bounds come from profile maxima and actual element sizes, not from
   arbitrary caps.
4. Restore is **all-or-nothing** into a quarantined, nonemitting target, under rechecked authority,
   with exactly one activation.
5. **Settlement must equal the natural next-step commit.** Settling commits exactly the deferred
   work the next natural step would, and nothing else. The H100 controls confirmed it: settled and
   closure-only arms behaved identically. A later suspicion that settlement made the model stop
   answering was traced to model behaviour that also occurs without any pause.
6. **Continuation checks need inputs that are independent of model behaviour.** A byte-identical
   repeat of a question the model chose not to answer goes unanswered even with no pause at all. A
   continuation probe therefore uses a distinct follow-up utterance.

## Decision

Introduce one contract at the "model package" boundary of the four-layer split:

- A **`StateProvider`** per session component declares a `ComponentDescriptor`: key, schema
  `(name, revision)`, `Disposition` (session state, shared asset, derived, absent at boundary),
  profile-derived `max_bytes`, `requires_settlement` and `durable`. It implements:
  - `readiness` (read-only);
  - `settle` (idempotent per boundary);
  - `capture` (read-only bytes);
  - `stage`, `install` and `discard` into a quarantined target;
  - `absent` (release evidence).
- An **`EngineDriver`** supplies acknowledged pause/resume, an authority check and one activation.
- The platform-owned **`LifecycleDriver`** sequences everything and enforces the rules above. Model
  code never orders lifecycle steps itself.
- **Continuity tiers** are negotiated from declarations only (`negotiate_tier`, guard-scanned like
  `negotiation.py`):
  - `RESIDENT_ONLY`: pause/resume in-process; a crash or worker loss is an explicit state loss. This
    is the entry tier for every new architecture.
  - `DURABLE_TURN_BOUNDARY`: granted only when every session-state component is durable and the
    package passes the conformance kit.
- The **conformance kit** (`run_kit`) runs these checks against a package's plant factory:
  - capture is read-only;
  - "not ready" is reversible;
  - settlement equivalence;
  - round-trip continuation;
  - bad candidates never activate (corrupt payload, wrong schema, missing or duplicate component,
    foreign session, stale target authority);
  - uncertain settlement is sticky;
  - release evidence;
  - the durable tier is declared.

  The reference plant passes all of them. Deliberately broken variants fail the check meant to catch
  each one.

## Mapping the existing MiniCPM-o path

| Component (key) | Existing implementation | Contract status |
|---|---|---|
| `stage0.thinker` | Stage0 codec (patches 20, 32); settlement via ADR-054 (patches 28–33); idle-listening boundary and evidence (41, 43) | durable candidate; settlement matched the expected commit on H100; the post-boundary non-response reproduced **without any pause** (a byte-identical repeat of an unanswered question), and a distinct follow-up was answered after pause/resume, so the lifecycle is exonerated |
| `stage0.ar_kv` | duplex-window AR KV codec (patches 22, 36); native target (patch 23) | durable candidate; device restore not yet exercised |
| `stage0.ar_request` | native request, window bookkeeping and private RNG (patches 24, 38–40); quarantined install (patch 25) | durable candidate |
| `stage1.talker_state` | Talker model state: audio state, committed condition and `CodecState` slot row (patch 44) | captured on H100 (5,679 B, v0.45); CPU install/discard; restore not routed |
| `stage1.ar_kv` | Talker KV via the AR KV codec with a Talker binding (patch 45) | captured on H100 (5,469,700 B, 89 tokens); restore not routed |
| `stage1.ar_request` | Talker `OmniRequest` and worker request through the request codec's `talker` profile: classified buffers, `RANDOM_SEED` generator and process RNG (patch 48) | captured on H100 (218,654 B, v0.48); strictly staged on CPU; restore not routed |
| `stage2.code2wav` | no per-request vocoder work; 64-hex prompt identity (patches 44, 47) | evidence passed on H100 (v0.47 and v0.48) after the patch-47 per-stage policy fix |
| `stage2.ar_request` | Code2Wav `OmniRequest` and worker request through the `code2wav` profile: chunk frontier, closed-segment predicate; the connector endpoint is never copied and staging requires the target's own (patches 48–49) | captured on H100 (16,683 B, v0.48); strictly staged on CPU; restore not routed |
| `shared.reference_audio` | `codes.ref`, 6 s / 96,256 samples, and `meta.ref_audio_sr`; stage-1/2 request components hold only a SHA-256 content commitment (patch 48) | declared `SHARED_ASSET` |
| derived session configuration | `duplex.session_config` and `duplex.runtime_config` in the stage-1/2 buffers; replaced by commitments that restore must meet with values rebuilt from the session's configuration (patch 48) | not a provider: an input to restore |
| `process.rng` | captured with each stage's request component (stages 0–2); staged, not applied | **missing** (activation) |
| delivery and heard frontier | platform playback ledger (ADR-011) | platform-owned, not a model provider |

The model package `semaphore_adapters/minicpmo_state.py` declares all ten components. It binds
them to engine utilities through a port and names each missing piece. Until restore is routed
and the missing captures exist, MiniCPM-o negotiates `RESIDENT_ONLY`
under this contract. That matches what the hardware evidence supports.

## Consequences

- New architectures onboard at `RESIDENT_ONLY` with readiness and release evidence only. The cost of
  durable recovery is paid per component and is visible in the tier reasons.
- The MiniCPM-o engine patches become provider implementations behind this contract. They need an
  engine-side plant factory (CPU fixtures today, hardware for device copies) to run the kit.
- The continuation workload question is decided (model behaviour, not lifecycle; see the campaign
  log). The Talker model state and Code2Wav evidence exist (patch 44). Next: Talker and Code2Wav
  KV/request components, process RNG, then routed restore and one activation.
- Draft scope: the protocols are Python and in-process. Cross-process transport (chunked to storage),
  encrypted publication (ADR-012) and the Go control-plane binding remain to be wired. A streaming
  tier (reversible pause mid-turn) is deliberately absent until a runtime supports it.
