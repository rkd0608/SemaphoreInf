# Multi-provider GPU provisioning: implementation and operational gap

2026-12-10 ET. Source assessment following the user's Modal comparison and Nebius
suspension report. Existing accepted direction: [ADR-082](../adr/0082-machine-provider-boundary.md),
[ADR-080](../adr/0080-provider-profile-catalog.md) and fleet placement in ADR-106.
This assessment does not authorize twenty provider integrations or change model/runtime gates.

## The product behavior

The customer supplies a pinned image, verified artifacts and execution requirements such as
one H100 and a session/scaling policy. Semafore selects an eligible prepared placement, obtains
machine capacity, verifies the host, prepares the runtime, routes sessions and meters usage.
Provider/region restrictions can be policy inputs, but basic deployment should not require the
customer to resolve our provider accounts, quotas or manual machine setup.

Modal publicly describes aggregating hardware across dozens of cloud providers and owning the
container runtime that places programs on that hardware.
[Modal is a computer, July 9, 2026](https://modal.com/blog/modal-is-a-computer).
Its GPU-health engineering article describes a globally autoscaling pool, provider ranking by
capacity/price with reliability adjustments, machine images/boot checks and ongoing GPU health
checks. [Keeping 20,000 GPUs healthy](https://modal.com/blog/gpu-health).
These are their published claims, not an independently inspected provider inventory. Their
private provisioner interface/account contracts are not established by those sources.

The relevant distinction is an operated supply pool: customer container demand is served from
capacity the platform operates, while the platform obtains/replenishes machines and handles
provider constraints. Provider-specific APIs remain underneath. An SDK accepting `gpu=H100`
does not create supply, raise provider quotas or guarantee that any eligible host exists.

## What is wired in Semafore

| Capability | Source and current boundary |
| --- | --- |
| Provider adapters | `cmd/sema-app/provider_catalog.go` registers real `ec2` and `nebius` catalog adapters. Docker/exec/local are additional development paths, not additional commercial GPU suppliers. Saying the architecture only supports Nebius is inaccurate. |
| Multiple configured placements | The provider catalog supplies profile identity, provider configuration, declared pricing, allocation cap and optional placement storage/registry. Selection is validated; the fleet owns one demand count across placements. |
| New-worker selection and refusal fallback | `pkg/directory/appdir/fleet.go` ranks placements by declared price, enforces fleet/placement/org limits, skips full/cooled placements, and tries another after definite provider refusal. It has a bounded cooldown, copy-pending state and reported denial/backoff. |
| Exact workload eligibility | `provider_capabilities.go` and the adapters enforce provider/GPU allowlists, exact GPU shape, pinned worker image, independently verified identity, isolation/private routing and required transport. No implicit precision/model/GPU substitution. |
| Artifact/image placement | `fleet_placement_copy.go`, `placement_artifacts.go`, and `placement_bundle_store.go` copy and record the exact revision bundle/image before allocating there. Workers receive placement-bound version grants and independently verify bytes. |
| Host lifecycle and authority | Provider create/list/delete/inspection, prepared revision enrollment, allocation/epoch fencing, warm scaling, retirement and usage accounting are shared above provider APIs. Unknown create commitment is kept distinct from definite rejection; it must not free quota or blindly double-create. |

The fleet is a real implementation with local/fake-provider/PostgreSQL evidence, not merely
an architecture sketch. The referenced historical catalog/capability proofs explicitly say
EC2 responses were simulated and live GPU qualification remains separate. Historical Nebius
GPU work is stronger evidence for that exact path, not qualification of EC2 H100.

## What the current incident exposes

- Provider procurement/readiness is not an operated, broad live supply pool. Profiles are
  explicitly configured; declared prices and bounded refusal fallback are not an automatic
  market-wide capacity/account-health/quota broker.
- The user reports Nebius suspension. That provider must be treated as unavailable pending
  support/restoration and fresh inventory; its retained resources are not free fallback supply.
- Current AWS reads show P-family On-Demand quota `Value=0.0` in the four checked regions
  (`eu-north-1`, `us-east-1`, `us-east-2`, `us-west-2`). Stockholm has no owned images in the
  complete `describe-images --owners self` response and no pending P-quota requests in its
  complete quota-specific history response. No all-region image or quota claim is made.
- AWS `p5.4xlarge` is catalog-offered in all three Stockholm AZs and reports one H100 with
  81,920 MiB GPU memory and 16 vCPUs. An offering is not a live capacity guarantee.
- The EC2 adapter has GPU/profile matching and the repository has an H100 runtime profile,
  but `infra/worker-ami/provision.sh` currently accepts only `l4|a10g` in its driver-install
  branch. The staging AMI builder is a CPU path. A correct current-source H100 image/provisioning
  and real device/runtime check are necessary; merely selecting H100 in JSON would be a shortcut.
- The selected 17.55 GB model also needs the reviewed public-import source/CDN bootstrap and
  disk-backed preparation integration from the [deployment proposal](reality-quest-hosted-proposal-20261210.md).

A suspended/zero-quota/unprepared placement should eventually be excluded before attempting
launch. Existing definite-refusal fallback still cannot help if every configured compatible
placement is unavailable. It cannot move an existing stateful session to a different cloud
without an explicitly supported recovery contract; new starts and live-session migration differ.

## Bounded next steps

1. Finish the already-selected AWS H100 path: review the exact request for 16 P-family vCPUs in
   Stockholm, prepare a pinned EC2 H100 image through the existing machine boundary, verify the
   device/driver/runtime/identity/private route, and complete verified model delivery/useful output.
   Do not allocate a paid control plane solely for this app until a viable GPU route is reviewed.
2. Make account/placement readiness visible and actionable: authenticated account status,
   current quota/headroom, image eligibility, observed capacity/refusal, stale-read timestamps,
   circuit/cooldown state and the customer-visible reason when no placement can serve a revision.
   Existing inventory/capacity observation work should be reused; audit it before adding a new service.
3. Qualify two independently usable supplier paths for the same declared app. Prove new starts
   fall back on real refusal, maintain quotas and identity/artifact fences, and retain uncertainty
   on ambiguous creates. A second region/account alone is a separate placement, not proof of
   twenty provider adapters.
4. Then expand suppliers through adapter conformance and prepared-image/network/billing gates.
   Add health-/latency-/artifact-readiness-aware ranking and supply-pool operations deliberately.
   Do not make the current customer deployment wait for an open-ended twenty-cloud build.

This is completion of the existing provider-neutral direction, not a proposal for model-specific
platform branches, arbitrary cloud credentials, skipped verification or transparent session migration.
