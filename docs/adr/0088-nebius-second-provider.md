# ADR-088 — Nebius as the second machine provider

Accepted direction, 2026-11-17. The user moved second-provider work forward
and delegated the selection. Live qualification remains open.

## Decision

Keep AWS as the first CPU and GPU placement. Add a separate Nebius placement
with the same worker, admission and session contracts. The first independently
hosted lane exercises the public edge and CPU fixtures on Nebius. It uses the
CPU lane to validate enrollment, private worker connectivity and cleanup before
qualifying an on-demand GPU profile. The GPU milestone adds a second source of
capacity for new sessions. A live session retains its worker and region.

Nebius is the first choice because its Compute API provides request
idempotency and inspectable resources, and its cloud has CPU VMs, private
networks, managed PostgreSQL, object storage and a registry. This also supports
an AWS-independent staging topology. Lambda's On-Demand API targets
GPU-backed VMs. That would be an option for an additional GPU pool.
[Nebius Compute API](https://github.com/nebius/api)
· [Nebius services by region](https://docs.nebius.com/overview/regions)
· [Lambda On-Demand](https://docs.lambda.ai/on-demand-cloud/overview/)

Catalog H100 profile: `gpu-h100-sxm/1gpu-16vcpu-200gb` in `eu-north1`.
This is a distinct placement from AWS `us-east-1`. A standby for US
latency targets needs a separately qualified US profile and available supply.
An alternate GPU type requires a revision that permits it.
[Nebius VM profiles](https://docs.nebius.com/compute/virtual-machines/types)

## Qualification order

1. Record the project, region, subnet and exact CPU or GPU preset from the
   provider. The read-only profile check emits these facts without credentials
   or addresses. Quota and live supply are separate observations.
2. Implement exact create and direct observation, asynchronous operation
   reconciliation, idempotency and owned-resource teardown. Reuse the
   common allocation ledger. Bind enrollment to the allocation and verified
   project, machine identity and private route under ADR-082.
3. Run one CPU prepared worker through a Nebius staging endpoint. Exercise
   public HTTPS and Auth0, both W0 fixtures with private worker TCP and UDP,
   usage, recycle and teardown. Record this as a second-provider attempt.
4. Qualify one H100, then compare the two worker pools on a frozen workload.
   Start with explicit placement. Add automatic placement only against
   measured supply, latency and cost for the named workload.
