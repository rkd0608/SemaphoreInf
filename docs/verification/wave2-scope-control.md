# Wave-2 scope control and the next bounded milestone

2026-11-05. Execution-priority correction requested by the user after repeated component fixes.
This note changes the work sequence, not the accepted [full-run contract](wave2-run-contract.md),
[ADR-016](../adr/0016-engine-session-state-qualification.md), capability claims or compute permissions.

## What went wrong with the work sequence

The component work addressed concrete ownership risks: stale publication, unconfirmed cleanup,
retained output/buffer owners and a GC reentry deadlock. The latest candidate has 19 reproducible
patches and 763 recorded CPU checks. Those are regression results, not a completion percentage.
They have not produced a complete session release verifier, a working all-stage state round trip,
an integrated serving image or a new GPU qualification result.

The next task repeatedly became another ownership component. That made the critical path too
open-ended. The existing plan already says to implement one worker/deployment path first and to
advance by concrete deliverables. Return to that constraint. Additional isolated cleanup patches
are not the default next milestone.

## Which requirements are necessary

| Work | Required for the chosen full closeout? | Boundary |
|---|---|---|
| Correct session authority, stale-owner fencing and honest release | Yes | Never release capacity or claim recovery on uncertain execution. |
| Complete state and cleanup coverage for the selected deployment | Yes | Every participating owner must be accounted for; unsupported capture refuses. Coverage of every possible engine mode is not required. |
| Actual typed save/staged restore/activation and continuation | Yes, under ADR-016/full-run contract | This is not a universal prerequisite to a basic serving experiment. It is part of the stronger recovery promise selected here. |
| Reversible pause at the claimed boundary, private heard context and measured memory | Yes, for the corresponding full-run claims | An idle-turn prototype does not satisfy streaming backpressure; public history does not prove private model input. |
| Integrated real serving, required operations, tested faults and one continuous hour | Yes | Exact image, model, transport, workload and acceptance bounds; local fixtures do not substitute. |
| Private codec graphs, resident slot pools and transport/executor optimizations | Conditional | Required cleanup/control work depends on what is actually enabled or resident. A private-lifetime flag being false does not prove the ordinary graph path is absent. |
| Custom processors, MRv2, NPU/ROCm, TP/PP/DP > 1 and other model families | Outside the first supported path | Reject unsupported configurations. Do not implement all variants to qualify one V1 path. |
| Density optimization, multi-region/multi-cloud, migration and broad fleet scale | Later gates | Do not silently add them to the first single-session qualification. |
| Every conceivable edge case | Not a finite acceptance criterion | Test a stated fault matrix; fail safely and preserve uncertainty outside supported recovery. |

An observed data-loss/fencing error or a required unsafe cleanup path is a real blocker. A speculative
future feature or unreachable configuration is not automatically one. Disabling an optional path is
allowed only with an explicit supported profile, startup/runtime confirmation that its owners are
absent, and appropriate quality/cadence/resource requalification. It cannot hide a live owner or waive
an accepted capability/SLO.

## Immediate profile finding

The reviewed engine base's `vllm_omni/deploy/minicpmo_4_5.yaml` declares `max_sessions: 16` and enables
HiFT, CFM and Code2Wav encoder graphs. The private state controls require an exclusive single-session
V1 TP1/PP1/DP1 deployment. The historical validation launcher in infra/validation/job.py does not
pass an explicit deploy-config argument. This source review does not attest the defaults inside the
old image or prove the configuration used in earlier GPU attempts.

At the time of this scope audit an exact candidate overlay/resolved configuration was missing. Freeze it before
claiming another optional engine path is mandatory. Keep the immutable model/source pins, workload,
sampling/precision and required transport explicit; choosing an eager/minimal graph policy would need
new performance/quality evidence, not an assumption that behavior or costs stay identical.

## Next milestone: one executable state-lifecycle path

The next engineering block has two reviewable checkpoints:

1. **Freeze one candidate profile and its state-provider map.** MiniCPM-o 4.5, dedicated local V1,
   one session, TP1/PP1/DP1, one hardware class and compatible revisions. Record exact graph/codec/
   processor/transfer policy, stage/session capacities and the chosen safe boundary. For each actual
   session component, identify the export, import and verification implementation or the named missing
   provider. Record shared immutable assets separately from session state. An absent provider is a
   blocker, not an empty component. The profile remains unqualified until runtime/image attestation.
2. **Demonstrate the state round trip or report the concrete feasibility blocker.** Use actual engine
   state owners and typed bounded components. Quiesce, export, restore into a nonemitting target,
   revalidate authority, activate and continue at coherent input/output/heard frontiers. Local CPU
   tests can establish codec/control behavior; GPU-only components remain explicitly unproved until
   hardware tests. A complete claim cannot omit KV, processor, Talker, codec/RNG or delivery state.
   Corruption or a stale owner must not activate partial state. FakeEngine/transcript snapshots do
   not count as this milestone.

After the first implementation pass, report either the working declared path with evidence or the
exact missing/incompatible component and the architectural choice it requires. Do not roll directly
into another open-ended cleanup sweep. A blocker must be tied to this path before it changes the next
work item. Major capability/scope changes need an explicit decision; routine authorized implementation
continues without another permission loop.

## Work admission and exit rules

For each new prerequisite, record the selected-path failure or accepted requirement, why existing
controls cannot satisfy it, and the observable pass condition. Prefer the smallest supported path
with explicit refusal elsewhere. Admit a fix for observed safety failures even during integration;
defer unrelated optimization or hypothetical support expansion. Re-run affected checks, then return
to the state-lifecycle milestone rather than treating a larger test count as its replacement.

The milestone is not complete until the declared state path works. If CPU evidence cannot settle
a device claim, name the bounded hardware experiment needed; do not invent a CPU substitute or demand
GPU results as a circular prerequisite to the first GPU experiment. A focused engineering GPU test,
the original Gate-A stability experiment and full Wave-2 closeout have distinct evidence scopes.
This does not waive the current image/release/preflight blocks or the user's choice to finish full
qualification prerequisites before another paid attempt.

After this block: finish the remaining selected-path cleanup verification and private context/memory
probes, integrate the exact serving image/harness, then short fail-fast hardware checks before the
continuous hour. Keep the [closeout checklist](wave2-closeout-checklist.md) as the acceptance map.

No code capability, image, test count, source pin or qualification result changed in this scope audit.
No GPU, cloud action, image build, source upload, compute reservation or publication occurred.

## Subsequent profile checkpoint, 2026-11-05

The [one-session V1 development profile](../../infra/engine/qualification/README.md) now includes an
overlay, inheritance-resolved deploy, provenance lock and offline verification tool. Five focused CPU
checks pass, including preservation of upstream sampling and rejection of conflicting CUDA stage
overrides, graph flags, duplicate stages and promoted capability claims. These are separate from the
recorded 763 engine checks; that full suite was not rerun for this profile-only change.

The [source provider map](wave2-state-provider-map.md) completes the first checkpoint and reports the
second checkpoint's concrete feasibility blocker: no coordinated all-stage export/import/activation
implementation exists. The next code deliverable is the real Thinker/streaming frontend codec, then
actual surviving-state coverage and composition. No state round trip or GPU readiness is claimed.
Native typed config construction, effective worker-policy attestation and measurements remain open.
The engine patch count, candidate image and capability flags are unchanged; no paid/cloud action occurred.

Subsequent implementation: [Stage0 typed component codec](stage0-component-state-codec.md), patch 20,
now demonstrates actual owner/frontend/audio-encoder KV round trips on CPU. It constructs detached
targets, with no all-stage activation or CUDA support. Continue with selected-runtime survivors and
provider composition. Full capability flags and paid-compute blocks remain unchanged.

Patch 21 adds the [private native/worker capture route](stage0-worker-capture.md), preserving resident
requests through the CPU codec. It is not frontend-authorized checkpoint publication, GPU copying or
target activation. Keep those gaps explicit when discussing the first hardware attempt.

Patch 22 implements [committed full-attention KV values and explicit host copies](ar-kv-component.md).
CPU detached pages continue the tested attention operation. This does not recreate native target
requests/allocator mappings/RNG or remaining audio-stage state. Continue toward that coherent target
and all-stage activation; CUDA behavior and full-size transport/resource sizing remain unqualified.

Patch 23 adds [isolated native target KV reservations](native-kv-target.md), with fresh page IDs,
verified copy/readback and explicit zero/free discard. Request metadata/RNG reconstruction, worker
registration/native restore control and all-stage activation remain absent. Continue that selected
path; this CPU component does not justify a hardware attempt or near-complete estimate.

Patch 24 adds [native request/worker metadata capture and RNG staging](native-ar-request-state.md),
with private generator continuation and matching inactive KV composition. The real native worker-wrapper
binding is corrected. Worker/scheduler installation, process RNG application and other-stage/device
apply remain open. Keep advancing toward the complete selected-path continuation; this partial result
adds no class support, paid-compute permission or near-complete qualification claim.

Patch 25 adds [quarantined parked AR registration/detach](quarantined-ar-installation.md) and actual
native next-input batch/page-table/sampling preparation on CPU. It verifies mutable staged metadata
against the original component and retains uncertainty on partial outcomes. Native/runner all-stage
wiring, model/audio/device apply, process RNG, coordinated activation and the integrated qualification
gates remain open. Continue that path; this does not justify promising the last fix before GPU testing.
