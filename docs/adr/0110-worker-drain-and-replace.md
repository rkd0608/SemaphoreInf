# ADR-110 Drain and replace a worker

Status: accepted 2026-11-20 for P22-C1.

**2026-12-16 amendment: in-place replacement.** On prod a replace of the only worker of a
`scaling.max_replicas: 1` app stayed `pending` forever: the extra worker it asked for was capped
by `max_replicas`, so the old one was never drained. A replace is now in place (drain now, and
the scaler allocates after the release) when the worker serves no ready, draining or recycling
replica, or when the workers of the revision that existed at the request (the replaced one
included) already reach `max_replicas`. The reply carries `mode` (`surge` or `in_place`) and a
`notice`; for a serving worker in place the notice warns of a gap in service. The controller's
reconcile pass applies the same rule, so stuck replacements finish, with one bound: it drains a
*serving* worker on its own only for a request newer than 15 minutes
(`inPlaceReconcileWindow`). An older pending request, such as one left before this change, waits
until the operator repeats `app replace`, which then applies it in place with the gap notice.
Workers that serve nothing are finished at any age. "Serving" means a ready, draining or
recycling replica at the moment of the check: a replica restarting after a crash counts as not
serving. The room count includes workers in every placement of the revision, so an app spread
over several placements may be replaced in place where the scaler could have surged.

## Context

P22-C1 needs "drain and replace a worker from the CLI and the API, with audit. Acceptance:
drain admits no new session and ends when the last one does; replace starts the new worker
before draining the old."

The platform already has the right drain primitive: ADR-073's operator release sets
`release_requested_at` on the allocation, moves its replicas out of admission (`draining` while
sessions are held, `retiring` when empty) and the controller releases the allocation once the
last session ends. Today only an admin-token operator route uses it; there is no
organization-authorized route, no CLI, no console action and no way to say "replace" — start a
replacement before stopping the old worker.

## Decision

1. **A drain is the existing compact ledger mark.** `POST /v1/orgs/{org}/workers/{id}/drain`
   (`deploy:write`, app-scoped) performs the same write as the operator release: one release
   timestamp and reason on the allocation, and `draining`/`retiring` on its routable replicas.
   It is idempotent and returns the same receipt. Nothing ends early: the controller still
   releases only after `held = 0`, so the last session settles naturally.

2. **A replace is a durable pending row, not a blocking API call.** Migration 0066 adds
   `app_worker_replacements` (one pending row per worker). `POST .../replace` records it after
   checking that the worker is running, not already releasing, and on the app's **active**
   revision; a candidate is promoted or cancelled instead. The API answers 202 immediately.

3. **The scaler is what starts the new worker.** The scaling pass counts pending replacements
   as one extra desired worker for that organization, app and revision, so the normal prepared
   start path (fleet price and capacity rules included) starts it on whichever placement has
   room. No second start path and no new provider call are introduced. `max_replicas` still caps
   the result; at the cap the replacement stays pending rather than evicting serving capacity.

4. **Drain only after the replacement is admittable.** After each scaling pass, any controller
   looks for a different, ready replica of the same revision with a passed gateway path whose
   allocation is running and not already releasing. When one exists it claims the pending row
   (`UPDATE … WHERE state='pending'`) and drains the old worker in the same transaction. The
   claim makes concurrent controllers harmless: at most one drains, and the others see `done`.

5. **Audit and read back.** Both actions write an organization audit row
   (`worker.release_requested`, `worker.replace_requested`) with the actor. `GET
   .../workers/{id}/replacement` returns the latest replacement so the CLI and console can show
   pending or done. The CLI exposes `sema-app app drain|replace --org … --name … --worker …`.

## Consequences

- Drain and replace are safe under load: no new session is admitted, no session is cut, and the
  old worker is stopped only by the existing drained-release path.
- Replace temporarily runs one extra worker (the overlap is the point) and respects fleet caps.
  It is not a way to exceed `max_replicas`; if the app is at its ceiling the request stays
  pending and the console says so.
- A replacement that cannot start (quota, capacity, unprepared artifact) is visible as a pending
  row; the operator can cancel by draining instead. Automatic cancellation and a timeout are not
  decided here.
- Rolling replacements across a whole revision remain the deployment rolling path (ADR-064);
  this is one worker at a time.
