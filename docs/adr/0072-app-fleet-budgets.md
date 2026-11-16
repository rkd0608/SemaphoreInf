# ADR-072: App fleet budgets

- **Date:** 2026-11-15.
- **Scope:** CORE-05b app-level budgets for prepared workers.
- **Builds on:** [ADR-070](0070-admission-and-staged-deployment-limits.md) and
  [ADR-071](0071-gpu-type-quotas-and-fleet-fairness.md).

Operators set and read app fleet budgets with `PUT` and `GET` on
`/v1/operator/orgs/{org}/apps/{app}/fleet-limits`. The app must belong to the supplied
organization. The route supports caps for live allocations, aggregate GPUs, GPU types, hourly
cost, and creates in the last minute. Partial updates preserve other settings, and zero clears
the specified limit. Each app can already stage at most one candidate. The configurable
`max_staged_deployments` cap applies to the organization.

An allocation must fit the budgets for both its organization and its app. Both checks occur
inside the existing organization-locked intent transaction, before contacting the provider. An
app's usage includes its active and staged revisions across every cluster. Unknown and
terminating allocations count toward live budgets. A recorded create counts toward the rate
until it ages out, even if the allocation has already been released.

[Migration 0046](../../infra/migrations/0046_app_fleet_budgets.sql) adds the app scope to the
fleet policy key. The empty app scope retains the existing organization-wide policies.
