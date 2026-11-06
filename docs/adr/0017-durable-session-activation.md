# ADR-017 - Durable session activation foundation

Status: Implemented and locally verified against disposable Postgres, 2026-11-04.

## Decision

Keep capacity and session ownership in the directory's Postgres authority. A singleton fleet row
contains a versioned placement snapshot; its row lock serializes admission and release. This deliberately
coarse MVP transaction trades throughput for a simple, verifiable capacity invariant. Partitioning the
fleet later requires another measured design change.

Trusted internal callers supply immutable measured profiles and tenant/model policy. The directory
runs the pure scheduler inside the transaction, after checking the expected fleet revision. It never
accepts a caller-provided winning plan. A successful transaction writes capacity, session metadata,
epoch 1, audit event and a RESERVED launch receipt together. Runner start is after commit; RESERVED
is recoverable launch intent, not proof the model is running. The identical create retry returns the
original receipt even with an old fleet revision; changed tenant, owner or workload is a conflict.
Closed sessions cannot be recreated. Ready acknowledgement checks the exact owner, epoch and lease.

Release requires trusted confirmation that execution has stopped (and the last shared container has
stopped before returning its budget). Lease expiry alone does not release capacity. Release atomically
closes the session, expires its epoch and returns capacity. A stale release cannot free another owner's
capacity. Removing a shared engine's founding session transfers its budget charge to a surviving session;
the engine budget is returned only when its last session is released.

Legacy TryBump cannot change ownership for activation-managed sessions: reassignment must eventually
use an integrated reservation/epoch transaction. Heartbeat must reject closed sessions. A DB commit
error is an unknown outcome to the caller; retry the identical request to discover the durable result.

## Limits

This is an internal foundation, not a public API, authentication layer, provider launcher or production
fleet registry. Host inventory is initially seeded once, empty; health updates, profile provenance/freshness,
tenant quotas, takeover/recovery and autonomous reconciliation remain separate work. A reconciler can
read RESERVED intents; it must not infer that absence of a ready ACK means no runner exists. No GPU
capability, measured profile or production qualification is added by this change.
