# Confirmed shared-memory cleanup: source and CPU evidence

2026-11-04. [ADR-029](../adr/0029-confirmed-shm-cleanup.md),
[patch series](../../engine/README.md), [manifest](../../engine/manifest.json).

This records the three-patch milestone. The newer [scheduler ownership evidence](scheduler-ownership.md)
records the fourth patch and 185-test CPU suite; whole-session absence and state recovery remain open.

The third patch implements acknowledged sender-thread cleanup of tracked shared-memory names and
lockfiles. It also repairs ownership tracking on partial writes and failed cleanup. Actual original
source methods reproduce both tracking failures; patched methods preserve the evidence for retry.

The CPU suite passes **134 tests**, including **30 new cleanup checks**, against the candidate
reconstructed from all three ordered patches. All 20 candidate files match the manifest, the reviewed
vLLM dependency source matches, and the owner ledger now covers **46 owners / 478 fields**. All 19
changed engine Python files compile on supported Python 3.12 and pass the engine Ruff rules. Platform
engine-test/tool lint and formatting pass. Prior adapter/validation results were not rerun this change.

New tests use actual POSIX shared-memory allocation/unlink, real sender/receiver threads, concurrent
Futures and the actual pinned vLLM Future-aware UTILITY dispatch method. Payload serialization is a
small byte writer collaborator; Linux lockfile locations are translated to temporary files on macOS.
No full vLLM runtime, model weights or GPU are loaded. Test names fit Darwin's POSIX name bound; actual
Linux deployment naming, IO behavior and performance remain to be qualified.

Verified cases include queue ordering behind a blocked write, exact prefix isolation, partial-write
tracking, failed unlink/lock deletion/probe, name recreation, explicit binding mismatch, live or missing
scheduler refusal, sender retirement, pre/post-cleanup deadlines, reactivated sender, cancellation,
bounded pending markers and stopped sender. Failed Futures reach the native utility failure channel.
A real held reader mapping remains readable after its name is unlinked: this is explicitly *not* full
memory or worker absence. All test-created segments are unlinked and threads exit after the checks.

The full production absence verifier still returns false. This primitive is not yet orchestrated by
that verifier or the platform supervisor. It does not enable native admission reuse, checkpointing,
packing, a candidate image or a paid GPU run. The engine-state export/import and qualification work
listed in the [closeout checklist](wave2-closeout-checklist.md) remains open. No cloud was contacted,
GPU credits used, source uploaded or new compute reservation made.
