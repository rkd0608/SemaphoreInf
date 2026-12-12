# ADR-137: operated provider extensions

2026-12-11. Implements the user's request for an extensible multi-provider GPU path and two
additional providers, Scaleway and DigitalOcean GPU. Extends ADRs080/081/082/087/100/104/106/112;
does not replace session authority, tenant quotas, artifact or image verification, or worker links.

## Decision

Provider registration lives in `pkg/provider/registry`, with a versioned lazy configuration
factory and exact-profile worker identity observer. The entire bounded catalog is validated
offline before credentials or SDK initialization. New providers do not change shared scheduling,
session transport or metering. The public `pkg/provider/conformance` kit is reusable by external
adapters. Production integration still requires source review and actual provider qualification.

Supply observations bind provider, immutable profile, placement and controller epoch. Four reads
may run concurrently per process, each with a 15-second deadline, refreshing every30 seconds
and expiring after60 seconds. Persistence has a five-second deadline and the existing live-member
database fence. Failed observations replace positives. A failed persistence fence invalidates the
local cache. Required account, image, quota and offering facts must be known and eligible; actual
physical stock remains uncertain until create. Observations do not reserve or guarantee capacity.

Each placement reconciles independently, with at most four concurrent inventory passes per fleet.
An initial successful inventory and a result newer than60 seconds are required for new starts.
Slow/unavailable suppliers do not block healthy suppliers' renewal, reconciliation or starts.
Supply refusal never disables existing-resource reconciliation. Definite create refusals may
fall back; ambiguous creates retain their ledger reservation and never cause duplicate fallback.
Existing shared organization/app/fleet caps and exact-revision artifact-copy gates remain in force.

Operator diagnostics are read-only and require the operator credential. Snapshots contain fixed
states and counts, never raw provider errors, user data or credentials. Reads recompute expiry
and controller liveness. API verifier catalogs route by the ledger's exact full launch profile,
allowing multiple zones, accounts and GPU shapes from one provider. Legacy one-profile settings
remain compatible; local-test and hosted identities cannot be combined.

Scaleway uses private GPU VMs, immutable image UUIDs, allocation/profile tags, a default-deny
security group and private-NIC/IPAM readback. DigitalOcean uses exact private image IDs,
VPC-only GPU Droplets and a profile-bound default-deny firewall. Both use the existing outbound
worker link, allocation/profile-bound HMAC enrollment plus independent provider inspection,
and pinned binary/GPU-runtime bootstrap. They create no shared cache volumes and refuse WebRTC
or multi-GPU shapes unsupported by this worker path. Provider credentials stay in the controller
or API process; workers receive only their allocation credential. API observers need read-only
provider permissions; controllers separately need lifecycle permissions.

DigitalOcean's documented `/account` response exposes the general Droplet limit, while GPU
entitlement is separate. Missing GPU entitlement stays unknown. A reviewed operator quota
observation may supply the missing fact only for its exact account/GPU, receipt digest and at
most24-hour window, intersected with current API account and complete usage inventory. This is
explicit operator evidence, not provider-signed or API-verified GPU quota. Expired/missing evidence
refuses new starts. The existing provider's own hard limits still apply to every create.

## Consequences and proof boundary

Adding an adapter requires configuration, read-only supply observation, machine/child lifecycle,
identity readback and conformance fixtures, then one registration. It still requires provider
accounts, quota, private-network/egress preparation and a qualified pinned worker image. There
are four cloud adapter implementations, not twenty qualified providers. Local recorded API and
PostgreSQL tests are not cloud capacity, hardware health, a baked image or successful inference.

Crusoe was assessed but is not enabled. Its published VM response omits a boot-image ID;
template-to-exact-image provenance needs resolution. The user chose DigitalOcean instead of
weakening image checks. Nebius is suspended per user and remains excluded from live operations.
AWS H100 remains the selected Reality Quest route, pending quota, immutable image and reviewed
launch inputs. No live IAM/DNS changes, paid launch or teardown follows from this ADR.

References: [Crusoe API](https://docs.crusoe.ai/api/),
[Scaleway Instance API](https://www.scaleway.com/en/developers/api/instance/v1),
[DigitalOcean private Droplets](https://docs.digitalocean.com/products/droplets/details/private-droplets/),
[DigitalOcean resource limits](https://docs.digitalocean.com/platform/resource-limits/),
[DigitalOcean account schema](https://github.com/digitalocean/openapi/blob/main/specification/resources/account/models/account.yml).

## Update, 2026-12-12 ET

User now explicitly requests Crusoe in addition to the existing providers, including its
eight-H100 host shape with reusable production placement. The read-only client/catalog/quota/
capacity foundation exists; full lifecycle and enrollment remain disabled pending independent
boot-image proof and host-runtime implementation. [ADR-138](0138-provider-host-capacity-and-workload-placement.md)
records the boundary. The optional physical-capacity state now refuses new starts on a fresh
explicit denial; unknown stock retains the bounded-attempt rule. No positive stock number is
treated as a reservation, and required account/image/quota/offering facts still gate starts.
