# Plan 34: operated, extensible GPU provisioning

2026-12-10 ET. User explicitly requested fully building/integrating the Modal-like GPU
provisioning path so providers can be added without core rework. Resumes local engineering
from the prior quota-wait pause. AWS quota request and paid deployment/source review gates
remain; no automatic twenty-provider procurement or live permission/teardown changes.

## Result required

One app spec declares immutable image/artifacts, GPU shape, transport and placement policy.
One shared controller evaluates provider/account/region/profile readiness, obtains and
reconciles owned machines, verifies enrollment and artifacts, supplies warm capacity and
reports typed unavailable reasons. A provider adds its API-specific configuration, observation,
lifecycle and identity adapters plus reusable conformance tests. Scheduler/session authority,
quotas, artifact verification and metering remain shared.

This extends accepted ADRs080/081/082/087/104/106/112 and health direction128. It does not
promise transparent migration of a live stateful session, interchangeable GPU hardware,
unlimited supplier capacity or twenty implemented adapters.

## Implementation and finite acceptance

1. Public versioned provider extension contract and registration; strict catalog validation
   precedes credentials/network initialization. Make machine/identity conformance usable by
   an additional provider without copying tests or editing core scheduling logic.
2. Common bounded readiness observations, bound to provider/profile/placement and controller
   epoch: account access/status, image eligibility, quota headroom and offered capacity.
   Unknown physical availability may permit a bounded create attempt; unknown required
   identity/image/quota facts do not become ready. A catalog offering is not available supply.
3. Read-only observers for AWS and Nebius using existing process credential paths. Bounded,
   complete pagination and fixed diagnostics; no credentials/raw errors in observations.
   Cache with explicit expiry, bounded concurrency/backoff, retain last failure and never use
   stale positives to authorize new starts. Existing inventory reconciliation keeps running
   for unavailable placements, so held resources are never forgotten.
4. Persist fenced readiness snapshots and expose safe operator diagnostics. Fleet selection
   uses the shared gate, declared policy/price and exact revision capabilities before create.
   One unavailable supplier cannot halt healthy suppliers; ambiguous creates still retain
   their reservation and reconcile rather than spill demand into duplicate machines.
5. Wire named single and multi-placement controllers through the same operational path,
   preserving existing organization/app/fleet caps and revision-bound artifact/secret gates.
6. Finish reusable pinned GPU worker-image preparation, including the selected EC2 H100 path.
   Keep actual device/profile/identity/network verification; no JSON-only H100 qualification.
7. Add a provider onboarding guide and runnable conformance entry points. Fault matrix covers
   account denied/suspended, zero/insufficient quota, unready/mismatched image, stale/wrong
   observation, bounded/repeated pagination, provider read timeout, fallback, ambiguous create,
   lease fencing, restart/reconciliation, tenant caps and artifact-copy refusal.
8. Run meaningful unit/race, real local PostgreSQL/API/controller integration and recorded
   real-shape adapter conformance checks. Existing legacy paths retain explicit compatibility
   where needed; production GPU paths require the readiness contract. Freeze exact runtime
   artifacts for the selected AWS hosted acceptance once quota and approved inputs permit.

## Proof boundary

Implemented components, simulated/CPU integration and real hosted GPU results are recorded
separately. Local tests do not prove provider capacity, a driver image or Qwen inference.
The immediate hosted acceptance remains one selected H100 Reality Quest path through
Semafore; provider expansion uses the same contract after it works.

## Current checkpoint

- Existing: EC2/Nebius lifecycle and worker identity adapters; configured price-first fleet
  fallback; prepared-revision/placement-copy gating; allocation reconciliation and limits.
- Missing: operated readiness observations/gating and durable diagnostics; public extension
  surface/onboarding; EC2 H100 install/image path and live validation.
- AWS request `3999ee7b67c94d77a5eb1319d4797490ZzMk7zCv`, case179695709500678, last verified
  `CASE_OPENED`, desired16 P-family vCPUs in Stockholm. No polling or paid launch by this plan.
- Nebius account suspended per user; no live Nebius operations until restoration.

## Additional providers, 2026-12-11 ET

User selected **Scaleway and DigitalOcean GPU**. DigitalOcean replaces the earlier Crusoe
candidate because Crusoe's documented readback did not establish the required exact boot-image
provenance. Both adapters, shared readiness/diagnostics, registry/conformance and catalog wiring
are implemented as local source. Neither neocloud has real account/image/network/GPU qualification.
No live provider operation, account change or paid allocation was performed.

This is an engineering checkpoint, not completed hosted acceptance. Remaining operational work
includes DigitalOcean multi-page size discovery (currently refuses pagination), stricter actual
shape/GPU eligibility readback and real provider image/network/identity/lifecycle qualification.
AWS H100 baking and deployment still require approved quota and a reviewed immutable launch.
The source-only IAM policy changes have not been applied.

## Production host boundary, 2026-12-12 ET

User explicitly requested Crusoe integration with its eight-H100 VM and a provider layer serving
varied production workloads, rather than application/benchmark-specific exceptions. Crusoe's
read-only signed catalog/quota/capacity foundation now exists; its launch adapter is not enabled.
[ADR-138](../adr/0138-provider-host-capacity-and-workload-placement.md) and
[Plan35](35-provider-hosts-and-workload-allocations.md) define the required generic separation of
provider hosts and workload allocations, plus explicit multi-device/isolation/lifecycle gates.
This advances that necessary boundary ahead of the older snapshot dependency, without claiming
snapshot or shared-host readiness. Customer apps retain their resource specs. Actual Crusoe
quota/stock/image provenance and full adapter/worker runtime acceptance remain open.
