# Shared-host execution continuation, 2026-12-12 ET

This continues the [authority checkpoint](shared-host-authority-20261212.md) under the user's
instruction to finish generic shared-host execution and Crusoe preparation while provider
answers are pending. It adds reusable platform mechanisms; no application/model/benchmark
identifier or inference-payload branch selects behavior.

## Implemented local execution path

Migration0094 adds a separate host enrollment record. An exact-profile independent provider
observer must verify the VM/project/shape/private route and actual immutable boot-image chain.
The challenge binds the host and host epoch, proposed host-agent epoch, provider reference,
profile/placement, ephemeral Ed25519 key and complete inventory digest. Redemption verifies the
signature and repeats independent observation. Only token hashes enter PostgreSQL. The API
derives separate host (`ht_`) and child-allocation (`aw_`) token domains from its process key;
that key never reaches a worker. Existing per-allocation epoch (`ae_`), TLS, artifact, secret,
image and gateway readiness checks remain in use.

Host inventory pins the agent executable, GPU runtime profile and canonical launch-config
digest. The last pin includes the resource and GPU idle/release policy, rather than letting a
worker choose an unreviewed residue tolerance. The provider-assigned VM reference is excluded
from that pre-create config pin, then independently bound by the signed enrollment challenge
and persisted separately for restart. Host identity/epoch and runtime policy remain pinned. Full UUID inventory is sorted/unique and bound
to the expected physical count/type. Missing facts refuse. Lost redemption replies can retry
the same challenge/token without incrementing the host epoch or reviving an expired lease.

The API endpoints are absent until `EnableHostEnrollment` receives a real, exact-profile
observer, process key, artifact store and ingress authority. Unknown observers refuse. Tenant,
allocation and operator credentials cannot act as host credentials. Redirects, oversized
responses, unbounded verification concurrency and overflowing TTLs refuse. The new host client
accepts HTTPS only, with numeric/local loopback enabled explicitly for tests.

Migration0095 gives each assignment separate, transactionally exclusive app and TLS ingress
ports, including cross-role collisions. A pre-migration active assignment with no authenticated
app port is quarantined with reservations retained. It is not upgraded using an invented port.

`HostPoolProvider` places existing ordinary revision allocations onto live, independently
enrolled capacity for the same organization and qualified physical profile. It rechecks all
revision/artifact/secret/image gates. The existing app/organization allocation quota path still
owns logical workloads; the physical pool independently owns whole-machine caps and exposure.
Concurrent/lost-reply placement cannot reserve a UUID or port twice. Empty/exhausted warm supply
returns a definite no-capacity result. Physical acquisition runs only when a qualified
`HostCapacityRequester` was wired at construction; it never changes hardware or grants
workload readiness.
Catalog selection uses explicit `provider: "hostpool"` with an underlying physical provider;
no default catalog enables it. This is an execution class, not a fabricated cloud provider.

The `shared-worker --config <private-json>` command owns the management credential in the
trusted host process and uses outbound worker links for each allocation. Its state file is
private, atomically written/fsynced and tied to the complete static config digest and separately recorded provider reference. An exclusive file
lock prevents two local supervisors using it. Restart reuses only current host authority;
expired authority cannot be re-enrolled over uncertain resident workloads. The separate
`--print-config-digest` path prints only the canonical pin without runtime/enrollment work.

The supervisor reconstructs the durable command list, bounds concurrent startups independently
of host renewal, and fences every command by immutable assignment/host epochs, revision/image,
resources, ports, name and exact UUID set. Slow image/artifact preparation cannot starve the
host lease. A conservative independent watchdog cancels local allocation agents before lost
host authority expires. Failed or missing commands retain reservations. No silent allocation
restart occurs under a stale command. Normal replacement uses the existing fenced allocation
lifecycle.

Each assignment runs its own existing agent, enrollment/epoch credentials, TLS ingress,
artifact verification, mounted pinned secrets, readiness and session/recycle reporting. Host
management/provider credentials never enter customer containers. A CPU assignment on a GPU
host requests no GPU devices. GPU assignments expose only their reserved full UUIDs. Workloads
have independent artifact roots, ownership labels, internal networks and routes.

The generic `HostAcquirer` coalesces same-organization/controller demand under the physical
pool lock. It reserves one immutable host intent within physical machine/GPU/exposure caps,
then requires the adapter's fresh independent launch qualification before committing an issued
marker and calling create. The adapter owns real provider image/project/network/quota/stock
checks and credentials. A lost create reply or missing/partial inventory never reissues the
same host, declares it absent or returns capacity. Operation receipts survive observations that
arrive before the create reply. Reconciliation fairly visits bounded pending work and requires
one independently ownership/profile/placement-bound resource before advancing to booting.
Unsupported demands refuse without acquiring a larger/different host. No provider teardown
exists in this path. The current CLI catalog factory remains warm-only until a concrete qualified
physical adapter is configured; Crusoe has no such factory while its contracts remain unresolved.

## Resource and lifecycle enforcement

Optional app `resources` specifies **total per-replica** `cpu_milli`, `memory_bytes` and
`disk_bytes`. Omission preserves old canonical specs/digests and uses explicit operator profile
defaults. Providers without resource-request support refuse explicit requests rather than
ignoring them. CPU/memory/disk values have finite integer bounds; manifests keep their existing
32GiB size/hash/overflow checks.

Shared allocations subtract 250m CPU and 256 MiB memory for bounded helpers/management, and
64 MiB disk overhead plus declared artifact bytes before sizing the workload. Two helpers are
each limited to 125m CPU, 64 MiB/no swap, 64 PIDs and 1 MiB shm, with no GPUs, read-only roots and no
logs. Their effective image/profile/limits/labels are inspected. Workloads receive explicit
CPU, no-swap memory, PID, shm and scratch bounds. Default-deny network isolation is retained.
Writable roots require Docker's actual storage quota option and matching readback; unsupported
backends fail startup. Strict read-only roots require matching bounded tmpfs scratch. Secret
workloads have logs disabled; other shared containers have bounded local logs. These controls
are not a qualification of a particular host filesystem or GPU runtime.

Cleanup cancels only the retiring allocation, waits for its agent to exit, reaps its actual
labelled containers/helpers, confirms secret-volume/network removal and deletes only its
private artifact root. GPU process absence and memory at the attested idle baseline plus the
frozen tolerance are checked on that assignment's UUIDs. Only then may the authenticated host
acknowledge release. Busy replicas, stale epochs, wrong names/devices or missing ancillary
cleanup cannot release ports/devices/budgets. Lost acknowledgements retry idempotently. No
physical provider VM/disk is destroyed by workload retirement or supervisor shutdown.

A healthy controller restart preserves host/allocation epochs and resident workloads, while
fencing the old controller's writes. New dispatch waits for explicit adoption by the same
controller ID's newer incarnation. Changed physical/class configuration refuses adoption of
existing residents instead of hiding them from the new controller. Host lease loss fences children, settles their sessions and
usage once under admission row locks, quarantines the host/assignments and retains physical
reservations. No lost host is automatically declared clean or live-migrated.

`HostPoolUsage` reports physical machines/GPUs, assigned reservations, ready free devices and
declared whole-host hourly exposure separately from logical app quotas. Unassigned GPU share
(CPU share for CPU-only hosts) estimates idle exposure with overflow-safe arithmetic and
retains integer remainder in idle. Pending/unknown/quarantined hosts remain fully counted.
This is not a provider invoice, customer billing policy or cost-per-success measurement.

## Verification

The complete affected Go race run passed 984 test results with 47 optional checks skipped,
using local PostgreSQL 17; vet and the safe build passed (`sema-hosts-pg-zjs4qi9p`). Subsequent
focused final guards passed 56 results/1 skip, then 57 results/1 skip after the real CLI smoke
check found and corrected a missing command-registry entry. The final dispatcher test invokes
`run(shared-worker ... --print-config-digest)` through the actual CLI registry. These focused
runs also passed vet and settled their databases. No product check was disabled to pass.

The cold-capacity tests exercise 12 concurrent requests, exactly one physical dispatch, a lost
create reply, independently observed VM before operation receipt, unknown/partial inventory,
pool-cap drift, unsupported acquisition mutation and separation from logical workload readiness.
Other checks cover signed inventory/role separation, stable replay, controller adoption/drift,
host expiry, eight concurrent warm allocations, resource/port/UUID bounds, sibling-safe release,
slow-start renewal and uncertain cleanup. Inspection/runtime tests use fixtures/fakes. Actual
Linux container/H100 qualification remains open.

Both final safe executables build successfully:

- macOS: `/tmp/sema-app-shared-runtime-20261212`, SHA256
  `641dfc27391c16b7316be2f560cac46e36e69f1ba013c6d592ff7dd41e92721f`.
- Linux amd64: `/tmp/sema-app-shared-runtime-linux-amd64-20261212`, SHA256
  `fa38b3256a58649151b52ec0474c3a77d9be110c4d9d9c2b6a8aa0520a72bc24`.

The actual macOS executable passes the offline host-config digest command and validates the
unchanged 15-file Reality Quest manifest (17,545,914,364 bytes), canonical spec
`18d5341f219399a19dd0fbb888f46f8a86154e83156de2efb38662a7ac7ac02e`.
This is metadata validation, not transfer/inference. The Linux executable was compiled, not run
on a qualified worker. Source-file hashes, raw-log identities, command outcomes and build-info
hashes are in the [credential-free receipt](shared-host-runtime-20261212.json). Executables were
built from the recorded modified source before Git publication; VCS build metadata records the
base plus dirty state. This is not the frozen paid-launch artifact pack.

All owned verification processes/databases completed and their jobs settled. Ten stopped private
database data directories were removed with the user's cleanup authorization, preserving logs.
Historical cleanup-only cloud records and all unrelated local data were retained.

## Open production/provider gates

Crusoe remains disabled for create/enrollment. Its current read-only API adapter and the shared
runtime are separate deliverables. The exact immutable boot-image readback and private-creation
request contract still need provider evidence; a fresh read-only observation completed 2026-12-12T15:01:39Z. H100 quota headroom remains 0
slices (two slices are needed for one 8-GPU VM); all three returned locations report quantity0.
Complete selected-project VM/template/custom-image lists are empty. This is scoped observation,
not a global capacity claim. Current public
[VM documentation](https://docs.crusoe.ai/compute/virtual-machines/accessing-vms/index.html)
says public assignment can be disabled, while the
[template API](https://docs.crusoe.ai/api/) describes only static/dynamic request values.
The v1alpha5 create documentation mentions custom-image IDs, but its example uses an image
name/tag and the returned VM schema still does not supply actual boot-image identity. That is
not sufficient evidence to change API versions or relax provenance.

Still required: the concrete Crusoe create/async ownership/child reconciliation and independent
enrollment observer and actual acquisition factory after those contracts resolve; a qualified
Linux filesystem/image-cache capacity policy and actual container/
GPU/sibling/fault acceptance; and the reviewed immutable launch/IaC/network/source freeze.
The generic cold-controller and local warm/runtime tests do not claim those provider pieces
are built or enabled. External-egress workloads,
WebRTC/UDP, detachable caches, cross-organization packing, fractional GPUs and distributed
multi-host engines are not added by this execution class. Existing dedicated classes retain
their contracts. Unsupported capabilities refuse; there is no promise of arbitrary workloads
without future supported capability work.

No cloud mutation, paid allocation, credential file, permission change, model download,
provider teardown or GPU inference was performed in this continuation. Historical suspended
Nebius cleanup-only registrations, the dirty root binary and the hook backup remain preserved.
