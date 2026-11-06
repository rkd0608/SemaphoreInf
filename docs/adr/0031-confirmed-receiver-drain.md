# ADR-031 — Confirm receiver-thread drain after request retirement

Status: Experimental source implemented and CPU-tested, 2026-11-05. This covers the scheduler-side
chunk adapter's receiver, not complete worker transfer absence, checkpoint support or GPU readiness.

## Decision

Scheduler cleanup can remove a receive registration while connector.get is still running. The
existing post-get identity check prevents late payload commit, but map removal alone cannot establish
that the read returned and released its local payload. Require a payload-free marker executed on the
owning receiver thread after earlier polls complete.

The native omni_confirm_receiver_drain utility refuses a live/unobservable scheduler request or an
unsupported adapter and returns the adapter Future. It does not block the engine-core loop. Confirmation
requires an already retired receive registration; it never retires live work on the caller's behalf.

While a marker is pending, load_async refuses a new registration for that internal ID before mutating
its metadata. The temporary gate remains held through acknowledgement publication, including callbacks,
so a new generation cannot race the check-to-ACK interval. Callbacks execute outside ownership locks.
Multiple markers share a reference-counted gate; cancelled markers keep their bounded queue slots until
consumed. Shutdown cancels pending acknowledgements and blocks new registration.

The receiver marker rejects reappearing registrations, unknown/remaining declared state and parked
owners. It removes stale unregistered entries requeued behind the marker. Work and pending confirmations
are bounded; a five-second marker deadline is checked before and after observation. A blocked read cannot
run its marker or report success. A timeout remains uncertain, without automatic retry or capacity reuse.

## Proof boundary

The result covers the chunk-adapter receive queue and declared request maps only. It does not attest
other worker connector loops, asynchronous output snapshots, mapped readers in other owners, KV page
reclamation, shared codec state or process-wide absence. worker_transfer_absence_verified and
admission_eligible remain false. verify_session_released remains unimplemented/default-false.

Receipt cancellation does not interrupt a blocked OS read or prove thread shutdown. Production closure
still needs all owners reconciled and verified, not a successful terminal or one partial drain receipt.
No image, GPU run, source upload, cloud call or new compute reservation occurred.

See [receiver evidence](../verification/receiver-drain.md) and the complete ordered patch series in
engine/. No upstream contribution or publication is part of this change.
