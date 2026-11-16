# ADR-071: GPU type quotas and fleet fairness

- **Date:** 2026-11-15.
- **Scope:** CORE-05b scheduling and organization policy for prepared workers.
- **Builds on:** [ADR-061](0061-session-demand-scaling.md) and
  [ADR-070](0070-admission-and-staged-deployment-limits.md).

## GPU type caps

The operator can update `max_gpus_by_type` through
`PUT /v1/operator/orgs/{org}/fleet-limits`. Each key matches the GPU type in the exact app
specification. For example, `{"max_gpus_by_type":{"H100":1,"L40S":2}}` sets separate
limits alongside the existing aggregate GPU cap. Omitting a key preserves its setting.
Setting its value to zero clears that type's cap. The operator view reports the live GPU
reservations by type.

The allocator counts recorded reservations across clusters before creating a worker,
under the existing organization fleet lock. Pending, running, uncertain and terminating
allocations consume quota. A terminate request frees quota after the reconciler confirms
the provider and its owned resources are gone. The cap covers active revisions and
surge workers and takes effect for new creates.

## Scheduling contested cluster capacity

Each prepared-worker scale pass gives an organization at most one recorded create before
offering a turn to the next organization. Within an organization the pass uses app order and
considers an app's serving deficit before its staged surge. It can skip an ineligible request
and try the organization's next request. The pass can distribute additional slots in more
rounds while unsatisfied demand remains.

The first turn goes to the organization whose last allocation intent in the cluster is oldest.
Organizations with no recorded intent go first. The ledger provides the order across controller
restarts. This policy governs new capacity assigned by the prepared scaler. Existing reservations
continue to count against the cluster cap, and the scaler retires capacity through the usual
idle and stale worker paths.
