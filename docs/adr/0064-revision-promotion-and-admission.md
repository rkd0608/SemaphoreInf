# ADR-064 — Revision promotion and admission

Status: Gate B rollout, rollback and app traffic controls implemented on the bounded local CPU
path, 2026-11-11. Hosted fleet rollout remains proposed.

Store immutable app revisions, deployment operations, and separate desired and active revision
pointers. A control write records the candidate and its operation atomically. An operation may
promote only while it owns the current desired state, after readiness and within rollout quota.
On cancellation, supersession or failed readiness, retain the active revision and reconcile
candidate cleanup. Rollback follows the same validation and readiness path.

Admission must check tenant authority, the app's admission mode and its active revision at the
same transaction boundary as quota and replica slot reservation. Define the app authority lock
order before changing admission. A request queued before pause or promotion must recheck that
authority on each attempt. A committed session retains its original replica and generation.
Drain old capacity only after its sessions release. Termination needs provider confirmation.

Backfill the legacy current app as its first active revision and preserve the existing endpoint.
Verify pending admission versus pause and promotion, promotion versus supersession, and
rollback versus rotation and controller restart on CPU before enabling the production path.

## First implementation

- Keep the existing registry as serving authority. Snapshot each organization-managed app
  from Gate A into its first active revision. Legacy tenant routes and schemas stay usable.
  The scoped direct deploy remains a bootstrap and identical-retry path. Stage replacements
  through the deployment API.
- Store the spec and exact app-bound secret version references on append-only revisions. A
  stage request uses an organization-scoped idempotency key. Its operation and desired
  pointer commit together. A newer accepted candidate supersedes the previous staged
  operation. Cancellation resets the desired pointer to the active revision. Stage and cancel
  leave serving replicas and sessions untouched.
- Staging itself has no serving side effect. The bounded local worker below adds readiness
  reporting and promotion for deploy and rollback operations.
- The gateway takes its member lock, then a shared app registry lock, then a replica slot
  lock. Revalidate the tenant, active app state and digest under the app lock. A waiting
  request must refresh its spec when the digest changes. Registry updates take the conflicting
  app lock, so a session claim is ordered either before or after the serving-state change.

## Bounded local rollout

The next CPU path uses one explicitly selected organization app and two fixed worker slots.
One slot serves the active revision and one can warm its staged replacement. This scope uses a
single ready replica per revision and retains the app's declared per-replica session capacity.
The provider scaler and generic agents do not own these local organization apps. Replica rows
carry the immutable revision ID as well as the spec digest, since a secret-reference change can
leave the digest unchanged. Runtime secret injection remains a separate hosted capability.

Candidate claim, staging, cancellation and promotion serialize on the app registry row.
Promotion verifies the current staged operation and a ready candidate replica with a live agent
epoch. In one transaction it changes the serving spec, active revision, current reference
metadata and operation status. New admissions select by the active revision. Older sessions
retain their replica. The worker retires superseded or previously active replicas when empty.
A failed candidate is settled without changing the active revision or repeatedly launching the
same candidate. Verify the full local path before claiming readiness or promotion support.

## Bounded local rollback

Rollback names a previously served revision of the same organization app. The operation records
that source and copies its exact stored spec, digest and secret version references into a fresh
immutable candidate. The candidate gets a fresh worker identity and goes through the same staging,
readiness, promotion and drain path. Repeating the request key returns the original operation.
The organization and app locks serialize rollback with staging, cancellation and promotion.

Stage and promotion verify that the revision's secret versions are available and app-bound.
Rollback preserves historical version IDs through ordinary rotation. A disabled or missing
version blocks a fresh rollback or its promotion. Runtime materialization, secret disable controls,
and resolution of mutable image tags to digests belong to the hosted path.

## Bounded local traffic controls

An organization app has a durable admission mode of `open`, `paused` or `suspended`. Traffic
controls take the organization write lock and then the app registry lock. Admission reads the
mode and active revision under the same registry lock before reserving a replica slot. The
gateway rechecks both on each queued attempt. The mode applies to new claims. Existing sessions
keep their replica and generation and follow their normal usage and release path.

Pause keeps the local worker eligible to maintain warm capacity. Suspension stops worker claims
and promotion, and retains staged configuration for later. The agent rechecks retirement under
the registry lock, moves an empty worker to `retiring`, and reserves its slot until the runtime
confirms shutdown. A lost lease leaves cleanup pending until the same local host reaps the
prior worker. Status reports `draining`, `cleanup_pending`, then `suspended`. Resume from
suspension requires confirmed cleanup and may return `warming` until the active worker is ready.
