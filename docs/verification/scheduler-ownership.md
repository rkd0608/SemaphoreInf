# Scheduler ownership and finished-state settlement: CPU evidence

2026-11-04. [ADR-030](../adr/0030-scheduler-ownership-and-finished-state.md),
[patch series](../../engine/README.md), [closeout gates](wave2-closeout-checklist.md).

This records the four-patch milestone. The newer [receiver-drain evidence](receiver-drain.md) records
the fifth patch and 203-test CPU suite. Full state/release capabilities remain open.

The four-patch candidate passes **185 CPU tests**, including 51 additional checks, after reconstruction
from the exact upstream base. All **21 candidate files** match the manifest. The Omni ledger still
tracks **46 owners / 478 fields**; the new vLLM dependency ledger tracks **12 owners / 238 fields**.
Both declaration/source drift gates pass. These counts do not establish complete state support.

The tests execute the actual new scheduler census, native core/orchestrator/manager/worker methods,
Talker cleanup hooks and actual pinned KV dataclasses. Collaborators isolate unavailable runtime/model
initialization. CPU tensors are real; the worker device fence is a spy/failure collaborator. No model
weights, CUDA runtime, full upstream runtime suite or GPU inference was exercised. Earlier POSIX/thread
checks remain in the full 185-test run; all test-created resources exit/are removed afterward.

Verified behavior includes:

- Missing request inspection leaves defaultdict ownership maps unchanged; no allocator API is called.
- Page aliases, null blocks, shared/exclusive references and deferred frees are distinguished. Malformed
  schemas/counts, identity collisions, unknown maps, excessive page work and output sizes fail explicitly.
- Core inspection refuses running, in-flight and distributed layouts. Stage reports require exact identity,
  bounded payloads and conservative capability flags; a lost native barrier or expired lease rejects results.
- A finish notification alone retains Talker state. The explicit settlement path clears only notified
  selected owners/slots without another forward and refuses live unnotified state. Failure retains the
  pending cleanup for retry; ordinary all-finished forward cleanup still works.
- Worker request, batch and sampling guards precede cleanup. Device-fence failure or ownership reappearing
  at the fence prevents it. Native scheduler/page ownership is checked before and after worker settlement.
- One combined source test connects the actual core, worker and Talker methods with real CPU state;
  only execution dispatch/device synchronization are collaborators. The ACK remains limited to that scope.

No positive whole-session resource-absence proof, checkpoint bytes, restored session, measured GPU profile
or image was produced. The default-false release verifier and paid-run preflight remain blocked. Current
production image pins, profiles and compute authorization are unchanged. Next required ownership work
covers receiver/worker transfer threads, async outputs, remaining model/shared codec owners and a complete
independent verifier before native admission reuse can be claimed.
