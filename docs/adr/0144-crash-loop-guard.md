# ADR-144 — A revision that keeps failing start-up the same way stops starting

Status — proposed, 2026-12-16. Built and tested on local Postgres 16; not yet seen on prod.

## Context

On 2026-12-16 a customer-style deploy of a vLLM vision app took over two hours. The pinned vLLM
image needs CUDA 13; the Nebius workers have a CUDA 12 driver. The app exited during start-up
(`phase: application_startup, reason: process_exited`) 14+ times on one worker. After the
worker was released as `never_ready`, the controller allocated a fresh H100 that failed the same
way, then another. Nothing told the customer the release could never work.

The existing dead-start bound (`worker_start_failures.go`) only counts workers that never had a
replica. A worker whose replicas crash-loop has replicas, so it never counted.

## Decision

- A revision's start-up **fails** when one (phase, reason) pair repeats N times within a window
  (default 3 in 30 minutes; `SEMA_START_GUARD_FAILURES`, `SEMA_START_GUARD_WINDOW`; 0 stops
  new marks) across any of its replicas and machines, and the revision has never had a ready replica.
- Only the app's own deterministic failures count: `process_exited` or `startup_timeout` in
  `application_startup` or `application_warmup`. Image pull, worker configuration, weight checks,
  secret delivery, mounts, image verification, cancelled starts and lost workers depend on the
  machine, the network or the provider and never count. Mixed reasons never add up.
- The mark is a row in `app_revision_start_guards` (migration 0105), keyed by the revision and
  copying the revision's own org and app. It is written by the worker's failure report (in a
  savepoint, so a guard error never loses the report), by the worker's next claim and by the
  controller's scaling pass.
- While the mark is open: the worker's claim returns nothing, the controller allocates nothing
  for the revision on any placement (`start_failed_halted`; both the single-cluster scaler and
  the fleet controller that prod runs), and releases the revision's workers through the
  normal drain path with reason `start_failed` (sessions, if any, drain first). Every other
  revision, including the active one when a staged candidate failed, is untouched.
- Status: app runtime revisions get `readiness: start_failed` and `start_failed` with a message
  such as `revision failed: app exited during start-up 3 times`; deployment and revision reads
  carry the same object. `sema-app deploy` stops at once with the message, what to do, and the
  last 20 lines of the app's own output (from the existing logs:read startup-log endpoint,
  redacted and stripped of terminal controls). `deployment status`, `deployment revision`,
  `app status` and the console overview and deployments pages show it.
- Clearing: a stage or rollback makes a new revision, which starts with no failures. Deploying
  the identical release again lifts the active revision's mark (audited as
  `deployment.start_retry`) and gives it N more attempts. A mark is also lifted the moment any
  of its replicas becomes ready; status reads hide a mark from that moment. Cleared rows stay, so
  failures before a clear never count again.
- An open mark holds in every process whatever its own policy says: the policy only decides
  whether new marks are made. An API and a controller with different settings, or a guard
  turned off after a trip, therefore never disagree about a revision (one refusing claims while
  the other keeps allocating would churn paid GPUs). Redeploying the same release clears an
  active revision's mark; a marked staged candidate is retried by staging again (a new revision).
  Setting `SEMA_START_GUARD_FAILURES=0` does not lift existing marks.

## Safety

- A revision that has ever had a ready replica (now, or in `app_replica_timeline`) is never
  failed by the guard, so a serving or once-healthy revision cannot be stopped by it.
- Workers are released only while the revision has no ready, draining or recycling replica.
- Every query is keyed by the revision ID taken from the worker's own allocation or replica
  row, and status reads also match the caller's org and app, so one organization's failures can
  neither stop nor be seen by another.

## Not covered

- Local rollout agents (`LocalRolloutDirectory`) and legacy non-organization apps are unchanged.
- A healthy revision whose new replicas crash on one bad host is left to GPU health (Plan 38 M4)
  and the dead-start bound. Failures count per revision, not per host, so a never-served
  revision with one bad host among several can trip, and its other still-starting workers are
  released after the stale grace; redeploying the same release retries it.
- The thresholds are not yet tuned against prod data.
