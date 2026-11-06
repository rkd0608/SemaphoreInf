# Worker receive generation: source and CPU evidence

2026-11-05. [ADR-032](../adr/0032-worker-receive-generation-fence.md),
[reproduction](../../engine/README.md), [remaining gates](wave2-closeout-checklist.md).

All **six patches** reconstruct from the pinned upstream base. All **24 candidate files** match their
manifest hashes. The complete source CPU target passes **227 tests**, including **24 new worker
receive checks**; all 23 candidate Python files compile and pass the engine's Ruff and format checks.
The Omni owner ledger checks **52 owners / 563 fields**; the pinned dependency ledger still checks
**12 owners / 238 fields**. These are reviewed declarations, not exhaustive runtime ownership proof.

Three checks execute the original upstream methods and reproduce acceptance of a stale async payload
after replacement, a stale full payload after replacement, and a ghost full payload after cancellation.
The candidate checks execute the selected real register/poll/clear methods with real threads and
event-controlled connector I/O. They hold a read in flight while cancellation/replacement happens,
including reuse of the same request object. They cover async AR, async generation and full-payload
delivery, binding changes, ignored registration, empty polls without cursor creation, repeated active
registration, normal delivery and ownership changes between the first and final commit checks.
Payload helper functions are isolated collaborators; these checks do not initialize vLLM or a model.

The source patch also updates existing upstream worker fixtures to use actual receive registration,
and adds a four-case regression using the real mixin host. Those upstream tests were **not executed**
in this CPU environment; the full upstream runtime is unavailable. Their presence is not additional
passing evidence. The 227 count is exclusively the platform's isolated engine-source CPU suite.

The full suite also reruns earlier CPU tensor, native control, thread and POSIX SHM checks. No GPU,
weights, CUDA behavior, Linux deployment I/O, image build, cloud authentication, source upload or
compute reservation was involved.

The fix rejects late publication by an obsolete local registration. It does not prove worker I/O
drain, asynchronous output settlement, packet replay/durability or safe reuse of a wire key. Complete
resource absence, remaining model/shared-codec owners, typed checkpoint/restore, private heard-context
comparison and integrated GPU qualification remain open. Admission release remains default-false;
current deployment pins and paid-run blocks are unchanged.
