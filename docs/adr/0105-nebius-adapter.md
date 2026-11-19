# ADR-105 — The Nebius adapter

Accepted, 2026-11-19 ([Plan 22](../plan/22-mvp-backend-and-providers.md) P22-B3; Plan 18
PROV-08). Builds on [ADR-088](0088-nebius-second-provider.md), [ADR-100](0100-one-control-plane-regional-edges.md)
and [ADR-104](0104-provider-adapter-contract.md).

## Decision

**Client.** The official Nebius Go SDK (`github.com/nebius/gosdk`, MIT), authenticated with a
service account key whose path is in `SEMA_NEBIUS_SERVICE_ACCOUNT_FILE`; the SDK exchanges and
refreshes tokens (user decision, 2026-11-19).

**Placement is operator configuration.** A Nebius profile is an entry in the provider catalog
(`"provider": "nebius"`), never a customer choice and never a command-line provider flag.
Customers do not choose clouds; the platform does (ADR-100, and Plan 22 P22-B6).

**Create.** One VM per allocation, named after the allocation (names are unique in a project)
and labelled with cluster and allocation. The create carries an idempotency key derived from
the allocation, so an SDK retry or a repeated create returns the first operation; a name
already taken is resolved by reading that VM. The call returns when Nebius accepts it;
reconciliation observes the outcome. Definite refusals are typed (not enough resources →
capacity, quota failure → quota, bad request or missing referenced resource → invalid profile,
permission → rejected); anything else is ambiguous (ADR-087).

**Resources.** A managed boot disk from a pinned image ID (never an image family), deleted with
the VM and checked afterwards so none lingers; one interface on the profile's subnet with an
ephemeral public address and exactly the profile's security group, which admits only the
gateways' egress addresses. A deleted VM disappears: not found is authoritative absence.

**Enrollment.** Nebius has no signed instance identity document. The controller derives an
allocation's launch credential from `SEMA_NEBIUS_LAUNCH_KEY` and puts it in the VM's boot
script; the worker reads its own VM ID from the metadata service
(`metadata.nebius.internal`) and proves the challenge with the credential; the API derives the
same credential, checks the proof, then reads the VM through the Nebius API: running, in the
project, named and labelled for the allocation, the profile's preset, subnet and single
security group. The route is the public address Nebius reports.

**Workers behind 1:1 NAT.** The VM cannot see its public address, so it listens on all
interfaces and advertises the address the API verified, returned with its enrollment
credential (`--advertise-host verified`). The stored route records that it is public.

## Risks and limits

- The launch credential is readable by the VM and by holders of instance-read permission in
  the platform's project. It proves only its own allocation, enrollment is single use, and the
  route comes from the Nebius API, not the worker. App containers must not reach the metadata
  service; the egress isolation that blocks it is checked in the first live run.
- One Nebius profile per API verifier for now; several need a verifier keyed by profile.
- GPU revisions wait for the GPU worker image (P22-B2), as on EC2.

## What a live run needs

A service account with compute editor rights in the project and its key file; a security group
admitting TCP on the ingress port (and UDP on the ICE port) only from the gateways' and relay's
egress addresses; a worker image with the pinned agent; the launch key in both the controller
and the API; the profile in the catalog and `SEMA_WORKER_NEBIUS_PROFILE_FILE` for the API. Each
paid run needs its own approval.
