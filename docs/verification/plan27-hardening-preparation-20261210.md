# Plan 27 hardening preparation

2026-12-10 ET. Review proposal only; no IAM/network changes, resource creation, paid run or
teardown. The current Nebius membership could not be read: CLI authentication required a fresh
sign-in and the bounded non-browser attempt ended with `context deadline exceeded`. No live
membership/resource inventory or current absence claim follows from this attempt.

## Why this work is needed

Private networking limits who can initiate a connection to a worker. It does not by itself
limit what that worker can access outbound or what its cloud identity can do. The selected
threat model assumes customer code can compromise its guest. Narrow cloud authority, host
egress destinations, and container network isolation address different parts of that risk.
This is the existing CORE-02d/Plan 27 boundary, not a new benchmark optimization.

The [December 1 inventory receipt](plan28-q009-inventory-20261201.md) reports two approved
deletions: the standing world-open worker ingress rule and the controller's tenant-editor
membership. Do not repeat those deletions blindly. The receipt retained project admin for
the controller and recorded a separate worker tenant-editor membership. Its raw temporary
directory is unavailable in this session, so the dated curated receipt is historical evidence,
not a newly rehashed or live-verified inventory.

The [December 2 local private-path proof](plan28-private-prep-20261202.md) covers dial-out
links, no-public-IP profiles, destination-scoped host egress resolution and isolated Docker
workloads. These local results do not establish the currently attached live rules or roles.

## Concrete proposed delta, pending inventory

| Principal/control | Target behavior | Required before any live change |
| --- | --- | --- |
| Worker identity `serviceaccount-e00cr8zx214mm31x8b` | Remove broad tenant-editor membership after replacing required image-pull authority with a dedicated scoped grant | Fresh full membership/permit inheritance read; actual registry and repository identity; verify pull-only behavior and denied publication/administration under the candidate grant |
| Historical membership `groupmembership-e00yzhhx6empp6t83q`, parent `group-e00dq4ap9z763s4x24` | Delete only this membership if it still matches the recorded worker and parent | Re-read exact ID, member, parent and version; identify all consumers; record exact replacement grant first; obtain change approval |
| Controller `serviceaccount-e00txs1ygf4hhjpqxr` | Eventually replace broad project admin with the necessary scoped operations | Separately prove VM/disk lifecycle, worker identity attachment, inspection/cleanup, registry publication and any required IAM operation. No known narrow role is asserted here; retain current authority until a reviewed replacement is proved |
| Per-run private worker security group | No ingress, only declared egress destinations/ports | Resolve current stack control/link addresses, registry/storage endpoints, provider DNS and metadata addresses; inspect every attached SG and subnet route so an extra broad rule cannot defeat the intended policy |
| Customer container | Cannot reach host metadata, management/control endpoints, database, peer workers, host DNS or arbitrary internet | Repeat isolated-container probes under the actual runtime/network setup; do not infer this from the VM's SG alone |

No new role name, registry ID, grant ID or final destination IP is invented in this proposal.
Provider roles must be checked against the current
[Nebius role reference](https://docs.nebius.com/iam/authorization/roles), which supports custom
groups and tenant/project/resource-scoped permits. A general `viewer` role is not automatically
equivalent to registry pull-only authority. The exact registry authorization choice stays open.

## Host dependency matrix

| Purpose | Existing frozen contract | Scope and proof |
| --- | --- | --- |
| Control plane | TCP 443 or 8443, named control origin | Host enrollment/liveness only; resolve the selected origin and verify epoch-authenticated operations |
| Gateway links | TCP 18444/18445, applied link destinations | Outbound mTLS only; no public worker address or inbound worker rule; stale epoch must refuse |
| Registry | TCP 443, selected regional registry | Host image pull needs worker identity; demonstrate exact digest pull and denied out-of-scope access |
| Object storage | TCP 443, declared storage endpoints | Selected prepared artifacts via scoped grants; no broad storage administration grant inferred for worker |
| DNS | Port 53, exact provider resolver | Host dependency; actual TCP/UDP requirement must be pinned from provider/runtime evidence |
| Metadata | TCP 80, exact provider metadata address | Trusted agent dependency; inaccessible to customer containers |

The implementation in `staging_nebius.private_egress_rules` requires individual `/32`
destinations and refuses missing purposes, broad ranges and management/peer addresses under
public-service purposes. `resolve_private_egress` resolves only declared run dependencies
once and retains the resolved policy. DNS changes require a new reviewed policy rather than
silently broadening an existing group. Metadata/DNS literals in unit tests are synthetic inputs,
not confirmed live destination selections.

`cmd/sema-app/prepared_worker.go` configures `agent.NebiusRegistryAuth(agent.NebiusMetadataToken)`:
the trusted worker pulls placement mirrors with its VM service-account token read from the
mounted file `/mnt/cloud-metadata/token`, not an HTTP token fetch. That file must never be
mounted into customer containers. The host also
reads its instance ID for enrollment (`pkg/provider/nebiusprov/identity.go`). Therefore blocking
all host metadata access would break instance-ID enrollment on the selected path. The token-file
and HTTP dependencies are distinct; permitting metadata HTTP does not establish token-file isolation.
Keep that limited host dependency while
testing container metadata denial independently. Nebius documents metadata access from within
the VM in [its metadata reference](https://docs.nebius.com/compute/virtual-machines/instance-metadata).
No token or metadata user-data endpoint was queried during this preparation.

## Read-only inventory and change-review packet

After fresh Nebius sign-in, read the exact `project-e00grpdppr00rfn67esey8` / `eu-north1`
scope and its parent tenant. Capture all pages of instances/disks and relevant accounts,
groups, group memberships and access permits, plus registry/repository metadata, worker subnet,
routes, every attached SG and every rule. The current CLI exposes `group-membership
list-member-of` and `list-members`, not a generic membership `list` command. Verify their
current flags before building the collector. Do not read credentials, service-account key
material, secret payloads or metadata tokens into the packet.

Produce a credential-free packet binding raw record hashes, versions, parents and exact
principal/resource IDs to the proposed changes. Include current consumers, the replacement
grant, expected allow/deny outcomes and readback. The historical two `benchraw` cleanup-only
registrations remain unresolved; do not presume they are absent or delete them as hardening.

For apply review, the proposed order is: establish and verify replacement worker access,
re-read all exact preconditions, remove only the confirmed broad worker membership, then
read back memberships/permits and run bounded allow/deny probes under separately authorized
resources. A failure retains uncertainty; it does not authorize restoring broad access or
deleting shared resources. Controller narrowing is a separate reviewed delta.

## Local validation and open gate

The existing staging Nebius policy/profile regression passed **25 tests**. No product code or
security policy was changed in this preparation. This is focused source review and a concrete
proposal, not a complete security audit or hosted qualification.

Still required: fresh authenticated inventory, registry role selection, actual final service
destinations, review/approval of the exact IAM/network diff, and approved hosted private-worker
allow/deny/epoch tests. The reason to finish this before customer hosting is containment of
customer-code compromise; benchmarking throughput does not establish that containment.
