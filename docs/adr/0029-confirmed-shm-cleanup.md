# ADR-029 — Acknowledged shared-memory name cleanup

Status: Experimental source implemented and CPU-tested, 2026-11-04. One part of ADR-028's release
verification work; complete worker/transfer absence remains unimplemented and native capacity stays held.

## Failure and decision

Executing the original pinned SharedMemoryConnector methods establishes two lost-ownership cases:
a failed write after segment creation can leave a segment without a pending-key record; cleanup can
remove that record before a failed lockfile deletion. Neither best-effort return nor queued cleanup
establishes that reclamation completed. Tests reproduce these cases using actual POSIX shared memory.

Record the write intent under the connector ledger lock before creating the lockfile or segment.
Retain records on unlink, lockfile or observation failure. The bounded background sweep forgets a
record only after both resource names are observably missing. This adds connector-lock duration around
shared-memory writes on the sender thread; performance and cross-process Linux behavior need qualification.

Add cleanup_prefix_confirmed for bounded tracked names and exact numeric chunk suffixes. It removes
lockfiles, unlinks names and probes shared-memory name absence. Failure retains evidence and raises.
A missing/unobservable resource is not silently equated with successful verification.

The chunk adapter places a confirmation marker behind earlier sender jobs. It requires an explicit
internal/external ID binding, refuses a live sender, rechecks deadline and sender state after cleanup,
and completes a Future only when the marker runs. Cancelled markers retain their bounded queue slots
until consumed; shutdown cancels pending acknowledgements. A blocked/dead thread cannot produce an ACK.

StageEngineCoreProc.omni_confirm_shm_release exposes this through the existing Future-aware UTILITY
channel. It refuses a live or unobservable scheduler request and an unsupported adapter. It does not
block the core loop while waiting for the sender. No new public realtime client event is added.

## Limits

The trusted caller must preserve the exact internal/external binding before scheduler cleanup removes
its mapping, and retire producers before requesting confirmation. Prefix verification is only over
tracked names in this connector, not an enumeration of all host resources or another engine instance.
A five-second marker deadline is not a promise to interrupt an OS operation or blocked sender thread.
Timeout is an uncertain outcome; it does not authorize capacity release or an automatic paid retry.

POSIX unlink can leave a reader's mapped memory alive. A real local test retains and reads such a
mapping after confirmed name removal. Every report explicitly keeps mapped_reader_absence_verified,
worker_absence_verified and admission_eligible false. It cannot satisfy verify_session_released.
The complete worker/scheduler/KV/shared-codec/receiver verification and platform integration remain open.

The reproducible third patch and expanded owner ledger are in engine/. No image, GPU allocation,
source upload, production pin/profile promotion or compute reservation is authorized by this change.
