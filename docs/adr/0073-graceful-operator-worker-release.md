# ADR-073: Graceful operator worker release

- **Date:** 2026-11-15.
- **Scope:** CORE-05d prepared allocations, building on
  [ADR-059](0059-replica-allocator-ownership.md) and
  [ADR-064](0064-revision-promotion-and-admission.md).

An operator can send `POST /v1/operator/allocations/{allocation}/release`. The API returns a
durable receipt and a status URL. Repeating the request returns the same receipt, including
after termination. The request and audit event commit with the change that closes admission
on the allocation's replicas. Busy replicas drain and empty replicas enter retirement. Worker
enrollment, fresh claims and transitions back to ready or recycling are refused after the
request. The current epoch can still renew and report a confirmed stop.

The controller discovers pending releases from the ledger on every pass. It waits for
currently held sessions, then uses the existing grace period to let a reachable worker stop
and report cleanup. If the worker cannot confirm within that period or its lease lapses,
the controller can request provider termination. An ambiguous create remains charged until
reconciliation can confirm absence or find and retire the worker.

The allocation stops counting as usable supply at drain time. It still counts against the
app, organization and cluster capacity caps until provider reconciliation confirms
termination and checks owned child resources. The status endpoint reports `release_requested`
while an in-flight create is being reconciled, `draining` while the worker remains active,
and `cleanup_pending` until the provider settles. The final status reports whether inner
cleanup was confirmed or unobserved.
