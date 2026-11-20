# ADR-106 — One controller places workers across clouds

Accepted, 2026-11-20 ([Plan 22](../plan/22-mvp-backend-and-providers.md) P22-B6). Builds on
[ADR-100](0100-one-control-plane-regional-edges.md), [ADR-104](0104-provider-adapter-contract.md)
and [ADR-105](0105-nebius-adapter.md).

## Context

Customers never choose a cloud (user, 2026-11-19): like Modal, the platform keeps pools on
several providers and decides where each worker runs. Until now a controller drove one catalog
profile, so capacity on a second cloud could not be used without an operator moving it.

## Decision

**A fleet is several catalog profiles under one controller.** `--provider-profile a,b` (operator
configuration) starts a fleet; one profile behaves exactly as before, cluster name included.

**Each placement keeps what only it can do.** One allocator per profile, with its own cluster
name (`<cluster>-<profile>`), provider adapter, controller lease and cap (`max_allocations` in the
catalog entry, or `--max-allocations`). It reconciles, confirms suspects, releases dead and stale
workers, and terminates through its own adapter only.

**Demand and limits are counted once, across the fleet.** Supply, an app's `max_replicas`, a
revision's surge limit and the per-app lock span every placement, so two clouds never both start
workers for the same waiting sessions, and asking one placement directly cannot exceed the
app's ceiling.

**Each new worker goes to the cheapest placement that can take it:** declared price per worker
(instance plus GPUs), among placements the revision allows (ADR-104), with room under their cap,
not cooling down for that revision, and not in dead-start backoff. A definite refusal (capacity,
quota, invalid profile, rejected) leaves no intent, cools that placement for the revision for two
minutes, and the same pass tries the next placement. An ambiguous create holds its slot, as
before. A placement block is recorded only when no placement can serve the revision.

**Idle workers leave the dearest placement first.**

## Consequences and limits

- A Nebius refusal on a Nebius-only revision never spills onto AWS.
- Price is the declared catalog price; measured supply and latency come later (Plan 21 P21-6).
- A fleet scales prepared organization revisions only; the development path for unprepared
  apps keeps the single-profile controller.
- Per-cluster fleet gauges are not refreshed in fleet mode yet; pass and reconcile counters are.
