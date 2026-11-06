# Confirmed receiver drain: source and CPU evidence

2026-11-05. [ADR-031](../adr/0031-confirmed-receiver-drain.md),
[reproduction](../../engine/README.md), [remaining gates](wave2-closeout-checklist.md).

All five patches reconstruct the candidate from the original upstream base. **203 CPU tests pass**,
including **18 new receiver checks**. All **21 candidate files** match the manifest; the 20 changed
engine Python files compile and pass engine Ruff. Platform tools/test lint and formatting pass.
The Omni owner ledger now tracks **49 owners / 491 fields**; the separate vLLM dependency ledger remains
**12 owners / 238 fields**. Both drift gates pass. No complete-state capability follows from those counts.

The new tests execute the actual receiver loop, load/poll/cleanup methods, confirmation marker and native
utility handler with real threads and Futures. Connector I/O is an event-controlled collaborator, so a
read can be held in flight while real cleanup/control paths run. A weak reference proves that a late
returned payload is no longer held when the successful drain receipt arrives. Other tests cover stale
requeue removal, new-registration fencing before metadata mutation, reentrant callbacks without a lock
deadlock, remaining/unknown maps and queues, reappearing registrations, deadline expiry, cancellation
bounds, shutdown, invalid identities and live/missing scheduler refusal.

Earlier CPU tensor, native control, cleanup and POSIX SHM checks run in the full suite. Test-owned
threads and segments are cleaned up. Full upstream runtime suites, actual model weights/inference,
Linux deployment IO, device behavior and GPU resource reuse were not exercised. No image build,
GPU allocation, source upload, cloud authentication or compute reservation was performed.

The receipt is limited to the scheduler-side chunk receiver. The worker's separate connector runtime,
async outputs, remaining model/shared-codec owners and a complete independent release verifier remain
open. Whole-session admission release stays default-false; checkpoint/restore and integrated GPU
qualification remain unimplemented/unpassed. Current image pins and paid-run blocks are unchanged.
