# ADR-109 Cold start by step from the existing timelines

Status: accepted 2026-11-20 for P22-A2/A4.

## Context

The approved console mockup shows "cold start by step". The data already exists: migration 0036
appends an allocation's launch milestones (intent, provider running, challenge issued,
credential redeemed, agent joined, artifact grants, artifact verified) to
`app_allocation_timeline`, and migration 0035 appends each replica's state, startup phase,
gateway-path admission and first held session to `app_replica_timeline`. `startTimings` and
`launchTimings` already turn those rows into timed starts for the operator's worker status
(ADR-084's clock rule: every duration on the directory clock). What is missing is a read the
console can show: per-step medians for one organization and app over a window, and the same
launch on a worker's detail.

## Decision

1. **No new write path and no new table.** The aggregate is computed on read from the two
   existing ledgers. Deleting or reshaping a ledger row would change history; the app's existing
   retention already keeps these rows, and the read is bounded.

2. **A launch is selected by its intent inside the window.** Allocations are chosen by
   `created_at` (the intent row's time) in `[from, to)`, organization-scoped, newest 500. A launch
   that started in the window but has not finished is still counted by its recorded steps; a
   missing milestone is absent, never zero.

3. **A step is the delta from the previous milestone.** The narrative order is fixed: provider
   running, challenge issued, credential redeemed, agent joined, artifact grants, artifact
   verified, replica claimed, gateway path healthy. `replica_claimed` is the replica's first
   `starting` state after the intent; `gateway path healthy` is its first gateway-path event.
   Only steps at least one launch recorded appear, in that order, with their own count.

4. **Medians are nearest rank** on step seconds, matching the session measures' rule (ADR-107),
   not an interpolated quantile. p95 is the 95th nearest rank. The whole-launch p50/p95 uses
   intent to first gateway-path admission.

5. **The worker detail reuses the same read.** `ConsoleWorker.launch` carries the milestones of
   that allocation's first launch, so the console's per-worker view and the app's aggregate
   cannot disagree. The call is skipped when a schema predates the ledgers.

## Consequences

- The console's cold-start card is auditable from two tables and matches the operator status the
  controller already reports.
- A failed or unfinished launch still contributes step timings, so regressions are visible
  rather than filtered out.
- Recycles are not part of this read (their steps are on the replica timeline); a recycle card is
  a later decision.
- The window is the same fixed preset set as the cost read (1h, 6h, 24h, 7d, 30d), so the pages
  share a vocabulary and the server rejects unknown values before the store.
