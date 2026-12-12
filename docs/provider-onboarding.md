# Adding and operating a GPU provider

Read [ADR-137](adr/0137-operated-provider-extension.md) and
[Plan34](plan/34-provider-neutral-gpu-provisioning.md). A provider extends machine supply;
session ownership, quotas, verified artifacts, image identity and metering remain shared.

## Adapter contract

1. Implement `appdir.PreparedRevisionProvider`, `ProfiledProvider`, `NamedProvider`,
   `GPUProfiled`, `Inspector`, `ChildInventory` and `provisioning.Observer`. Implement
   `PagedLister`/`CreateObserver` when the API has paged inventory/asynchronous operations.
   Return `ErrNotCreated` only for a documented definitive rejection. Every other create error
   holds its reservation. Fully read bounded inventory or return an error; never turn a failed
   or partial list into authoritative absence. Deletion must recheck ownership and be idempotent.
2. Validate configuration offline and return a lazy factory. Pin image IDs, network, shape,
   binary digest and runtime-profile digest. Declare only capabilities the worker actually has.
   Refuse unsupported GPU counts, transports, caches and unresolved image/artifact bindings.
3. Observe account status, exact image eligibility, quota headroom and product offering with
   read-only API calls. A product listing is not actual available supply. Unknown required facts
   refuse starts; failed/expired observations cannot authorize them. Optional physical `capacity`
   can be ready, denied or unknown: a fresh denial refuses new starts; unknown allows only the
   existing bounded attempt after required facts pass. Stock is not a reservation or exact
   fleet count. Map provider quota units to whole machines before reporting headroom; never
   assume that quota units equal application GPUs. No auto quota increases.
4. Implement enrollment from a signed provider identity or the existing allocation-bound
   credential contract plus independent API readback. The API derives the route from observed
   private NICs and checks the immutable image, shape, account/project and allocation. Workers
   cannot select a verifier. `workerboot` supports the latter contract without sharing provider
   API credentials or changing session protocols.
5. Register the versioned adapter and both legacy/exact-profile identity constructors at the
   composition root in `cmd/sema-app/provider_catalog.go`. Supply factories/observers can live
   in another package. No allocator, scheduler, admission or model-specific branch is needed.
6. Run `conformance.Run` and identity checks with a recorded API transport. Include lost reply,
   repeat create, refusal, complete pagination, foreign resources, slow deletion, owned-child
   cleanup and tampered identity. Where an API lacks stable quota/capacity error codes, retain a
   generic definite refusal and explicitly report those discriminator cases as unsupported;
   do not invent provider error codes to make tests pass. Then qualify the actual provider.

## Runtime wiring

Use the same reviewed catalog on controller and API. The controller selects named profiles with
`--provider-catalog` and `--provider-profile`; named single profiles use the same fleet path as
multiple profiles. Set `SEMA_WORKER_PROVIDER_CATALOG` on the API for exact-profile enrollment.
Do not combine it with the older `SEMA_WORKER_EC2_REGION` or individual provider-profile settings.
The API must contain every profile the controller may use. Its provider credentials should allow
only independent observation, and its launch keys must match the controller's per-provider keys.

Operator-only supply readback: `GET /v1/operator/provider-supply`, with the existing operator
Bearer credential supplied in the process. `reason` is recomputed from observation expiry and
controller liveness. This is supply diagnostics, not proof of a ready app or useful output.
Initial/stale inventory also gates starts; resource reconciliation continues independently.

Scaleway process inputs: `SEMA_SCALEWAY_SECRET_KEY`, `SEMA_SCALEWAY_LAUNCH_KEY` (32 bytes as64
hex digits), and either the shared API catalog or `SEMA_WORKER_SCALEWAY_PROFILE_FILE`.
DigitalOcean inputs: `SEMA_DIGITALOCEAN_TOKEN`, `SEMA_DIGITALOCEAN_LAUNCH_KEY`, and shared catalog
or `SEMA_WORKER_DIGITALOCEAN_PROFILE_FILE`. No credentials belong in catalog JSON or repository
files. Existing AWS instance-role/observer and Nebius process-only credential paths remain.

Scaleway must have a private network with working outbound NAT/DNS, a stateful default-deny
security group, an organization-reviewed zonal GPU quota and an exact private local-storage image.
DigitalOcean must have a VPC with outbound NAT/DNS, VPC-only GPU support, a profile-tag-bound
firewall with no inbound rules, an exact private GPU image and explicit fresh GPU-quota evidence.
Its generic account Droplet limit never substitutes for GPU entitlement. The quota receipt is
operator evidence with a maximum24-hour lifetime and must be frozen/reviewed with the launch.
Profiles without it remain gated. Private-network membership is not cross-cloud routability;
these two adapters use the already-supported outbound worker link and do not advertise UDP.

## Images and hosted acceptance

Build an immutable x86_64 image with the frozen Linux CLI, matching GPU runtime JSON, pinned
Docker/driver/toolkit, user-namespace remapping, no-new-privileges and the pinned helper image.
Regenerate CDI before Docker on each boot because GPU UUIDs differ. Run the real shared
`worker-preflight` on the selected hardware, remove build credentials/SSH/cloud-init state, then
record the provider image ID, binary/profile digests, ingredient receipts and actual preflight.
Do not treat a custom image's existence or JSON fixture as this proof.

The EC2 script `infra/worker-ami/provision.sh` supports `WORKER_GPU=h100` with explicitly supplied
driver/toolkit/profile and static Docker archive digests. Physical H100 baking/preflight remains
pending. A qualified image must pass enrollment, exact image/artifact verification, readiness,
useful output and lifecycle/retention checks through Semafore before a provider is promoted.
Review the exact frozen source/IaC plan and live IAM/DNS delta before any paid launch. Historical
cleanup-only registrations and the user's no-automatic-teardown instruction remain in force.

Crusoe currently has only the read-only client/catalog/quota/capacity foundation. Its VM shape
is separate from workload GPU assignments; no application spec is rewritten to fit the VM.
See [ADR-138](adr/0138-provider-host-capacity-and-workload-placement.md) and
[current evidence](verification/crusoe-integration-20261212.md) before treating it as enabled.

Shared-host preparation uses a separate explicit whole-host `gpu_count` and
`worker-preflight --shared-host`; it does not change prepared-worker's single-GPU execution
contract. The durable host reservation and inspection components exist locally, but enrollment,
execution, disk/egress enforcement and complete provider lifecycle remain gated. See the
[shared-host authority checkpoint](verification/shared-host-authority-20261212.md).


## Shared-host execution continuation (2026-12-12)

The explicit warm-capacity `hostpool` catalog class now uses authenticated host/assignment
commands and separate child identities. Its config binds `pool`, the underlying `provider`,
`physical_profile`, `placement`, `gpu_type`, `default_resources` and an exclusive `port_start` /
`port_end` range. Controller construction supplies its durable store. Selecting this class does
not acquire a VM or enable an unqualified provider observer. No default catalog selects it.

The private `shared-worker` bootstrap pins the agent, GPU profile and complete launch config,
then runs independently bounded allocation agents through outbound links. Ordinary app specs
may declare total per-replica `resources` (`cpu_milli`, `memory_bytes`, `disk_bytes`); old specs
retain their digests. Helpers, artifacts and bounded logs consume that total, and node OS/
image-cache headroom remains separate. Unsupported resource requests/backends/capabilities
refuse. See [runtime evidence and exact open gates](verification/shared-host-runtime-20261212.md).

Crusoe still has no enabled create/enrollment observer: current provider API image and private
creation facts are unresolved. Do not add a claimed capability, raw operator boolean or a public
IP workaround to make catalog selection pass. The generic cold-acquisition controller is implemented behind construction-time qualified
adapter wiring, with coalesced durable demand and no duplicate uncertain creates. Crusoe
factory/lifecycle/observer wiring and actual Linux/H100 acceptance remain required before it
becomes an end-to-end production provider.
