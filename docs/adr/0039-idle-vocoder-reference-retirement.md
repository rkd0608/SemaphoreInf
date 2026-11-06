# ADR-039 — Explicitly retire idle vocoder runtime references

Status: Experimental source implemented and CPU-tested, 2026-11-05. Tracked reference artifacts
only; complete codec/session release, state recovery and hardware qualification remain open.

## Decision

MiniCPM-o Code2Wav's ordinary finish notification removes request state, committed prompt ownership
and prefetch pins. Unowned runtime reference WAV files, prepared features and setup entries can
remain in its bounded warm cache. This is intentional caching, but ordinary finish alone cannot
satisfy the platform's explicit cleanup boundary. Preserve normal finish and caching behavior.

Add retire_idle_runtime_prompts on the model and private worker/native utilities. Require empty,
known model request/prompt-key/prefetch owners and no retained prefetch setup holder/features. Require
the actual backend type, bounded typed cache indexes, live owned temporary directory and typed unowned
runtime entries. Validate every identity and file layout before mutation. A runtime entry's digest,
cache ID and generated filename must agree; symlinks, changed paths and identity collisions refuse.
Default/model-supplied cache identities remain separate.

Bound prompt/features/setup indexes to 256 entries and directory metadata inspection to 512 entries.
Refuse orphan runtime backend keys and unexpected reference/temporary files; never delete unknown
files by glob. Use the actual backend setup-key layout, including zero when CFM bucketing is disabled.
No audio content or tensor values are read by retirement.

For each tracked entry, invoke the existing backend eviction method, unlink its owned path, confirm
file absence with lstat and confirm matching feature/setup keys are gone. Keep the registry entry
through uncertain eviction/unlink/observation outcomes so explicit retry can finish. Recheck owner
bindings and empty model state before reporting success. Already-confirmed earlier entries may be
removed before a later entry fails; partial completion never grants admission or an automatic reset.

## Control boundary

The worker requires the Code2Wav generation role and exact model type. Existing payload/output idle
checks run before and after device synchronization and after retirement, with model/runner/config/
registry identity checks. Pending async output refuses before model mutation. The native core requires
exclusive idle local scheduler/page checks, empty requests and the generation role, validates exact
scoped stage/rank/count/flag ACKs and rechecks scheduler/request/config identity. The caller must keep
the external barrier held while composing any larger release operation.

## Proof boundary

The result covers tracked runtime reference files and two declared backend cache indexes only. It
does not verify graph/resident/shared codec aliases, external tensor/file aliases, all model/session
state, other processes or allocator release. Removing an index does not prove all tensor storage is
unreferenced. Reports contain metadata/counts; broader codec/model/worker/admission flags remain false.
Unknown files remain untouched and block this component's confirmation.

This control adds no public pause/checkpoint capability and does not change normal LRU capacity,
reference normalization, default prompt policy, MRv2 support or transfer defaults. The unchanged
backend source is fingerprinted because its actual eviction/setup-key methods are dependencies.
The newly recorded vocoder field declarations remain unresolved for full typed capture and graph
ownership; declaration coverage is not implemented snapshot coverage.

The independent whole-session release verifier, remaining codec/model/output/device owners, complete
export/import/activation and coherent heard/delivery state remain unfinished. Private probes, exact
integrated image/runtime checks and GPU acceptance remain open. See
[CPU evidence](../verification/vocoder-reference-retirement.md) and the
[closeout gates](../verification/wave2-closeout-checklist.md).

No GPU allocation, image build, cloud action, source upload, new reservation or upstream publication
occurred. Existing image pins and paid-run blocks are unchanged.
