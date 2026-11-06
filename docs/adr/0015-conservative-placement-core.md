# ADR-015 — Conservative placement proposals before durable activation

Status: Implemented for local scheduling, 2026-11-04.

## Context

Wave 3 needs a deterministic admission/placement core without interpreting engine internals.
The H100 smoke established audio/reconnect behavior, not a measured session reservation curve,
lossless pause or a safe multi-session cap. Advertised engine capabilities alone cannot qualify
that model for shared placement. Directory ownership and capacity must still be committed together.

## Decision

`pkg/admission` validates trusted profile snapshots keyed by an immutable profile revision and
GPU/transport tuple. Unmeasured profiles are rejected. Host memory uses integer arithmetic and a
strict bound below floor(0.80 × device bytes); overflow and exact-boundary sums cannot be admitted.
Profiles supply measured session p95 bytes; the local core neither invents observations nor learns
an admission frontier from synthetic traces. Profile provenance and freshness remain the registry's
responsibility; no real smoke result is registered as a qualified profile.

`pkg/placement.Schedule` accepts value snapshots and returns proposals, preserving request order.
It uses best fit with stable host/engine tie breaks inside the required pool, zone and GPU class.
It skips unhealthy, cordoned or exclusive hosts and rejects duplicate known session identities.
It copies nested input slices; neither accepted nor rejected decisions mutate caller state.

- Shape A reuses measured native-container slots before opening another container. The whole
  container memory budget is charged once; its measured session cap is enforced separately.
- Shape B charges fixed model bytes plus measured session p95 for each isolated process.
- Isolation forbids native-container sharing. A profile without pause support is restricted to
  an empty, dedicated GPU, even when the engine advertises multiple sessions (D8).
- Inventory validation rejects duplicate identities, missing capacity, inconsistent engine budgets
  and capacity claims that exceed their recorded host reservation. Existing reservations remain
  present through host cordon/failure snapshots; a placement proposal cannot silently migrate them.

A plan carries `BasedOnRevision`. The caller must compare that revision and atomically commit its
accepted capacity claims, session transition and directory epoch before starting a runner. A plan
is never an ownership grant. That durable transaction, release/reconciliation, profile ingestion,
tenant quota policy and learned SLO frontier are separate unfinished integration work. No planner
is wired into a production create-session endpoint by this change.

## Validation

Tests cover integer arithmetic against an arbitrary-precision reference, deterministic fleet
permutations, memory/slot inductiveness across 200 fleets, dedicated placement, engine-budget reuse,
isolation, profile rejection, malformed inventories and cordoned-host behavior. Directory loss and
recovery wire tests complement these checks without claiming end-to-end GPU qualification.

CI now rejects failed coverage commands instead of suppressing their exit code. It enforces floors
per package: 85% directory/placement/metering and 75% other first-party packages. Generated protobuf
bindings are excluded. Coverage includes real local Postgres and Go-to-Python process integration.
