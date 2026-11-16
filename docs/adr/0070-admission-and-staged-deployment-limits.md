# ADR-070: Admission and staged deployment limits

- **Date:** 2026-11-15.
- **Scope:** CORE-05b, building on [ADR-061](0061-session-demand-scaling.md) and
  [ADR-064](0064-revision-promotion-and-admission.md).

## Session waitlists

The operator may set `max_queued` on an app or across its organization through
`PUT /v1/operator/orgs/{org}/session-limits`. An omitted or empty app selects the organization.
Zero clears the field. If both limits exist, a new waiter must fit under both. A live waiter is
one whose deadline has yet to expire in PostgreSQL. Grant retries share one existing waiter,
and a request that finds an eligible free slot can proceed without joining the queue.

The shared directory enforces the limit in the waiter insertion transaction. The organization
row protects the limit against a concurrent policy update, and a transaction lock serializes
changes that add queue entries for the same organization when a cap applies. A refused grant
remains redeemable until its expiry. The gateway returns HTTP 429 through the existing admission
error mapping. Lowering the cap leaves existing waiters to admit, cancel or expire.

## Staged deployments

The operator may set `max_staged_deployments` through
`PUT /v1/operator/orgs/{org}/fleet-limits`. The organization-wide cap covers staged rollouts
and staged rollbacks. The existing one-candidate-per-app rule still applies. The stage
transaction uses the organization write lock to check the cap, and atomically supersedes the
app's previous candidate when it has one. Retrying the same request with its idempotency key returns
its existing operation. State transitions out of `staged` free a slot. At capacity a request
for another slot returns HTTP 429, and zero clears the cap. The operator fleet view includes
the limit and the current number of staged deployments.
