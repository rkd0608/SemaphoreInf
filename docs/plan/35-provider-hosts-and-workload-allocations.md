# Plan 35: provider hosts and workload allocations

2026-12-12 ET. User-authorized implementation direction, [ADR-138](../adr/0138-provider-host-capacity-and-workload-placement.md).
Refines ADR-131's accepted host separation. Durable host/assignment authority, whole-host GPU
preflight and stricter container device inspection now have local implementation and tests.
Authenticated host/child enrollment, warm-pool placement, the bounded execution manager,
resource enforcement and host-loss fencing now have local source and checks. The generic cold-capacity state machine is implemented;
Crusoe acquisition/launch/enrollment wiring and actual Linux/GPU qualification remain open.
[Current source and proof boundary](../verification/shared-host-runtime-20261212.md).

## Deliverable and boundary

A qualified eight-GPU host can serve ordinary one-, two-, four- or eight-GPU allocations for
one organization, without changing engine code or inflating their requested GPU count. An optional generic
per-replica resource request can narrow the operator defaults. Compatibility still includes
hardware type, memory, transports, placement policy and qualified runtime behavior. Existing
dedicated allocation paths continue to use their current contract. New host scheduling is
explicitly configured per qualified profile and disabled by default until its acceptance passes.
Changing a provider inventory toggle cannot bypass capability/identity qualification.

No application name, model family, benchmark mode or special inference payload enters this
implementation. First-party engines use the same container/spec boundary as other customers.

## H1: durable host and assignment authority

- Add separate provider-host records: controller lease/epoch, account/project/zone, provider
  reference and asynchronous operation, exact immutable launch profile, organization ownership,
  lifecycle state, verified inventory and resource totals. Unknown creates hold their full host
  reservation and reconcile without launching duplicates elsewhere.
- Add allocation-to-host assignments with allocation/revision identity, immutable device UUID
  set, CPU/memory/storage budget, port assignment, assignment epoch and pending/running/releasing/
  quarantined states. Enforce UUID exclusivity and aggregate limits transactionally, including
  loading, releasing and uncertain assignments. Placement proposals alone grant no authority.
- Provider quota/fleet spend accounts for the whole host. App/organization workload limits account
  for allocations without counting the same GPUs twice. Report idle host cost/headroom honestly.
  Reuse existing app revision, artifact, secret, admission and session-metering contracts.
- Do not retrofit the old VM-bound allocator by simply relaxing `AllowsGPU`. Separate host
  acquisition from workload reservation, with explicit legacy dedicated-mode compatibility.

Pass: real PostgreSQL competing reservations cannot assign one GPU twice, exceed aggregate
limits, cross organizations, or dispatch under a stale controller/host/assignment epoch. Process
restart reconstructs active, uncertain and releasing work from durable rows.

## H2: host agent and multi-device worker execution

- Enroll a privileged management agent into a host-scoped identity. Provider API credentials
  never enter the host. A host identity cannot impersonate an application allocation.
- Attest every GPU UUID/type/driver/CDI mapping against the frozen host profile. Replace the
  existing single-device preflight/layout only through an explicit supported multi-device path;
  missing/extra/duplicate/mismatched devices refuse readiness.
- Accept only fenced, revision-bound assignments. Each allocation receives its own short-lived
  identity, artifact bundle, mounted secret versions, GPU UUID set, network namespace, container
  limits and route. Provider/allocation management credentials are never mounted into tenants.
- Inspect the actual container device exposure, cgroups, namespaces, mounts and process profile
  before serving. Multiple workloads on one host must not inherit a full-host CPU/memory budget.
  Resource/port assignments remain held after ambiguous start or stop results.
- Keep session pinning, per-allocation TLS/epochs, outbound worker links, image/artifact hash
  verification, secret scope, restart-after-session and actual GPU release checks. A host agent
  heartbeat does not prove an allocation ready or cleaned up.

Pass: actual Linux containers expose only assigned devices/resources; sibling allocations keep
their routes and identities; stale starts/stops fail; an allocation cannot read host management
credentials or another allocation's artifact/secret mounts. Real H100 tests establish the GPU
claims; local inventory fixtures cannot do so.

## H3: lifecycle, draining and failure

Scale-up first places onto verified healthy free capacity for the organization, then requests a
new eligible host within shared limits. Scale-down retires only empty allocations. A release
returns its UUIDs/budgets only after confirmed container/process absence and the existing device
baseline checks. Ambiguity quarantines the affected capacity. Host management/identity failures
quarantine the host. Host loss fences every resident allocation; recovery reports state loss
according to the app's existing declared capabilities rather than claiming live migration.

Drain refuses new assignments and preserves active sessions. Host retirement requires all
assignments released, children independently reconciled and an authorized retirement policy.
The current user's no-automatic-teardown rule remains in force for launched qualification
resources; do not turn a test cleanup path into permission to destroy retained resources.

Pass: restart, lost create reply, lost stop reply, duplicate dispatch, stale epoch, host/agent
loss, device residue and partial child inventory do not over-admit or prematurely free GPUs.
One allocation's recycle does not stop siblings. Preserve recorded failure outcomes and ownership.

## H4: Crusoe onboarding and production acceptance

Resolve the provider-owned chain from VM to immutable boot image before issuance of worker
credentials. Inspect project membership, template, actual NIC/subnet and any public addresses,
transport partition and root/data disks. An immutable template that contains a mutable image
alias alone is insufficient. Disks or other retained children need ownership-bound lifecycle
inspection and explicit retention semantics; unknown objects are never deleted.

Implement the adapter's host create/async-operation observation, get/list reconciliation,
ownership-safe termination and child inventory, then registry/configuration and independent API
enrollment observer. Use the shared conformance matrix and private worker link. Do not publish
a profile with capabilities the actual worker cannot satisfy.

Freeze exact source/binaries, driver/toolkit/image ingredients, GPU inventory/profile, networking,
host size, quotas, artifact/secret policy, acceptance workload and retention before reviewed
launch. Run ordinary app/spec placement, enrollment, useful output, per-allocation resource
checks, sibling isolation/recycle and fault cases. Exercise a second independent application
shape through the same path to check reuse. Multi-host failover needs separate physical hosts;
one eight-GPU VM cannot prove it. Record qualification scope and remaining limits explicitly.

## External blockers versus local work

Crusoe account reads work. GPU quota remains zero; current returned locations report zero stock.
Custom-image/template/storage quotas are also zero in the selected project. The independent
boot-image proof remains unresolved in the published VM/template readback. These block live
acceptance, not permission to weaken gates. Read-only API/catalog/quota/stock integration is
implemented; local H1 authority and H2 preflight/device-inspection components are implemented.
Warm-host allocation integration, declared physical exposure/idle attribution, authenticated
per-allocation execution and host-loss fencing are implemented locally. Generic cold acquisition/coalescing is implemented against the qualified-adapter contract.
Crusoe host create, operation observation, adoption by name and ownership-safe termination are implemented locally (`crusoeprov.HostAdapter`, Plan 38 M5) and stay disabled: no image proof, no registration. Host bootstrap, factory/registry wiring, the enrollment observer and real H2-H4 acceptance remain open.
