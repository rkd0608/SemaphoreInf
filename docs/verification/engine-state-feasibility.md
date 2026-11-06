# Pinned engine state feasibility assessment

Reviewed 2026-11-04. CPU/source review only; no engine patch, upload or GPU execution.

Later update: the user authorized experimental engine modifications under
[ADR-027](../adr/0027-experimental-engine-extension.md). This supersedes the no-fork constraint in the
candidate-path discussion below. The [scale/build plan](../plan/09-engine-and-platform-scale.md) is the
current implementation direction; complete pause/export/import remain absent.

## Result

The current pinned binding can support **resident-session reconnect**, not complete process/host recovery
or reversible generation pause. Keep checkpoint disabled and shared placement prohibited. No inspected
contract supplies all of ADR-016. A public history item is not the model's complete private state.

The existing [capability audit](gpu-engine-capability-audit.json) identifies the exact image, model and
engine commit. Its plugin source SHA-256 is
`72e5199d58ed0488fcdba5b8d733d32806eebdfd3420b0771b880ddd7de27af7`.
The previously retrieved local plugin source was re-hashed and matched that value. Inspection finds
append reservation/commit, per-session Python bookkeeping, model context commit and plugin capability
hooks, but no complete all-stage checkpoint export/import, output-watermark quiesce, resume-generation
or per-session GPU allocator ownership contract. This is a conclusion about the inspected contract and
our binding, not a claim that all engine internals or newer releases lack possible implementations.

Source provenance: [pinned plugin](https://github.com/vllm-project/vllm-omni/blob/5917730a4b02aedb44d374173cdc1b10484ccd52/vllm_omni/engine/duplex/plugin.py).
An attempted fresh web retrieval failed; this review uses the matching prior local source and existing
audit, and does not certify a newer upstream release. No engine source was vendored into the repository.

Our own [sidecar](../../adapters/src/semaphore_adapters/sidecar.py) explicitly rejects checkpoint/pause.
The previously retrieved duplex API documentation describes resume as reattaching/replaying a resident
session retained during a disconnect grace window. Neither cancelled generation, a frozen process nor
replayed transcript is sufficient for lossless engine recovery.

## Candidate paths

| Path | Compatibility with current decisions | Evidence required before adoption |
|---|---|---|
| Documented/upstream state hooks for this engine/model | Preferred; preserves replaceable-engine/no-maintained-fork policy | A versioned binding exposing all ADR-016 operations, new immutable pin and real GPU continuation/restore tests |
| Another supported engine/model with documented state operations | Allowed by engine neutrality; workload choice needs explicit recording | Source-level operation/state inventory followed by measured fidelity, pause, restore and capacity tests; no candidate is qualified here |
| Dedicated serving with resident reconnect and explicit state loss on worker failure | Can be an explicitly limited product milestone | Integrated lease/launch/stream lifecycle and continuous-session baseline; does not pass full Wave-2 GPU state gates or packing economics |
| Semantic checkpoint + replay | Separate proposed guarantee from the corpus | Explicit scope/ADR decision, privacy-compatible state representation and semantic fidelity/cost benchmark; cannot be relabeled exact state restore |
| Maintained private engine fork | Conflicts with ADR-006 | Do not proceed under current decisions; a substantial scope/maintenance decision would be needed |

## Recommended immediate sequence

Build the durable create/launch/ready/stop path with fake execution first, preserving capability gates.
Use a dedicated real runner only after an approved bounded validation run. In parallel with that work,
prepare an upstream integration proposal containing: safe barrier semantics, complete stage-state inventory,
manifest revision checks, import authority, private heard-context verification and allocator measurements.
A proposal is not an implementation; do not assume the work is a tiny patch or estimate GPU density from it.
External communication and new paid tests are not performed by this assessment.

The open technical decision is the supported state-extension path. Until it is evidenced, exact cross-process
continuity and economically safe packing remain blocked; building a generic serializer in SemaphoreInf
would not solve the absent engine contract. See [ADR-006](../adr/0006-vllm-omni-binding.md) and
[ADR-016](../adr/0016-engine-session-state-qualification.md).
