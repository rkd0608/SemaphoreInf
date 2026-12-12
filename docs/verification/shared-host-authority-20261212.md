# Shared-host authority checkpoint, 2026-12-12 ET

Historical f870c09 checkpoint. The [subsequent runtime continuation](shared-host-runtime-20261212.md)
supersedes its unimplemented-runtime statements; its original proof scope remains unchanged.

The user explicitly requested continued generic shared-host execution and Crusoe integration
while the account owner obtains provider answers. This checkpoint implements local authority,
preflight and inspection components of [Plan35](../plan/35-provider-hosts-and-workload-allocations.md).
It does not enable a shared-host controller, host enrollment or cloud provisioning.

## Source behavior

Migration0093 separates physical host intents, pinned pool caps, GPU inventory and workload
assignments from the existing app allocation ledger. Hosts belong to one organization. Positive
machine/GPU bounds limit physical inventory, including unknown, draining and quarantined hosts;
an optional configured cost cap also applies. Pool limit drift refuses instead of silently
increasing caps. These are physical pool reservations, not completed organization idle-cost or
shared billing integration. The existing app allocation quota path remains in use.

Host creation is marked issued before any provider dispatch. Reissuing is refused. A provider
reference only advances to booting; an authenticated host identity, exact device inventory and
trusted independent provider/image verification are prerequisites to recording readiness.
There is no public endpoint that lets a worker assert readiness or bypass image provenance.
The internal recording method is not yet wired to an enrollment verifier.

Assignments consume existing immutable organization allocation intents. They recheck eligible
revision/image bindings, prepared artifacts and secret versions, then reserve CPU/memory/disk,
an ingress port and exact free GPU UUIDs under a host row lock. Pending, running, releasing and
quarantined reservations all consume capacity. CPU and 1/2/4/8-GPU specs keep their original
digests; the legacy VM allocator's `AllowsGPU` behavior is unchanged. A maximum1024 outstanding
assignments per host keeps recovery reads bounded. No customer payload or model-name policy
was added.

Database-stored actor kind, controller epoch, host epoch, host-agent epoch and assignment epoch
are checked. Start confirmation additionally binds the resource request, GPU set and unique
container name. Draining stops new assignment. Release requests lock replicas against admission
and refuse busy capacity. Release confirmation requires the current host identity, exact
container/device set and positive actual container/process/baseline cleanup observations.
Wrong, partial or stale results cannot free resources. Metadata fixtures exercise the authority
contract; they do not establish actual GPU cleanup.

Controller recovery quarantines existing reservations and fences old commands. It reconstructs
held assignments from Postgres, without freeing GPUs. Automated re-attestation/resume, host-loss
session fencing and provider child reconciliation are still runtime integration work. No host
retirement or provider teardown method was added. Migration0006's replayed member-kind constraint
also accepts the new host identity, so restart migration cannot reject existing host rows.

## Worker and provider inspection

`worker-preflight --shared-host --gpu-profile <profile>` requires an explicit `gpu_count` in
the pinned profile, bounded by the existing16-device maximum. It checks runtime/user namespaces,
the complete unique inventory, model/memory/driver pins and each GPU's isolated container
exposure. Missing, extra, duplicate, wrong or leaked GPUs refuse. Existing prepared-worker
execution remains single-GPU and rejects a multi-device profile. Probe subprocess output is
bounded; the whole host preflight has a deadline. This diagnostic does not enroll or execute apps.

The application container path now pins `NVIDIA_VISIBLE_DEVICES` to the allocated IDs (or `void`
for CPU), overriding image/customer environment values that could broaden exposure. Before start,
it inspects Docker's effective device requests: exact IDs, no all-device count, extra request,
unapproved driver/options or mismatched visibility. Existing image, artifact/secret mounts,
container profile, limits and recycle checks remain. These checks are a prerequisite to sharing;
they do not prove sandbox isolation between organizations or shared-disk/egress enforcement.

Crusoe adds bounded, independently scoped VM detail, immutable-template detail and asynchronous
operation reads. Raw startup/shutdown scripts become hashes; raw operation error/result data are
not exposed. Missing optional child inventories remain unknown. Private-NIC checks refuse public
or unrecognized address families and missing explicit public-address absence. Readback does not
prove firewall/egress configuration, boot image or private VM creation semantics. A404 or failed
operation cannot conclude that a create or its children are absent.

## Local evidence and open gate

Real local PostgreSQL tests exercise racing GPU reservations, each resource bound, physical pool
caps, unknown creates, pool drift, wrong organization/actor kind, CPU/multi-GPU spec preservation,
busy-replica refusal, sibling independence, exact cleanup binding, stale epochs, drain, restart
and startup migration replay. Scripted preflight tests cover eight-device inventory and leaked
container GPUs; these are CPU fixtures, not H100 execution.

A stopped local Docker29.5.3 container, using an already present image, independently confirmed
the actual DeviceRequests shape: Driver empty, Count0, exact DeviceIDs, Capabilities[[gpu]],
Options{}. It was never started; no image was pulled. Only the owner-labeled test container was
removed and its harness job settled. The pinned helper image was absent locally; this check
therefore establishes Docker metadata format only, not helper/runtime or GPU compatibility.

The final affected Go race run passed914 test results with47 optional checks skipped across
provider/provisioning, agent, directory, API and CLI packages, using isolated PostgreSQL17.
Vet and the safe CLI build passed. Wrapper `sema-hosts-pg-1n_ibpa4` stopped its private database,
confirmed cleanup and settled its registration. An earlier broad run passed913 results but
failed the existing database diagnostics test because its fixture lacked pg_stat_statements
preload/I/O timing; the final wrapper enabled the documented settings. Product tests were not
weakened or skipped to pass. A new subprocess-bound test also caught an intermediate buffer
implementation bypass through an embedded ReaderFrom method; the final buffer does not expose
that interface and the actual oversized subprocess test passes.

Safe CLI: `/tmp/sema-app-shared-hosts-20261212`, SHA256
`0c2505b2945f21a06a8a268d6e20d77cae38e56261e291b451c2456a90a490b5`.
The final immutable host-intent read check passed a further focused real PostgreSQL/CPU race
selection (155 passed/14 optional skips) plus agent regression and vet, wrapper
`sema-hosts-pg-ilxb12n5`. The CLI was rebuilt afterward with the existing cache and standard
`-ldflags='-s -w'` release flags. An initial debug-symbol rebuild ran out of disk space;
the final stripped build passed and did not change runtime verification.
The existing full17,545,914,364-byte/15-file vision manifest validates, canonical spec digest
`18d5341f219399a19dd0fbb888f46f8a86154e83156de2efb38662a7ac7ac02e`.
This is metadata validation, not model transfer or inference. Invoking shared-host preflight
without an explicit profile/count correctly refuses before any runtime probe. The dirty root
binary and historical backup remain untouched. Current
Crusoe quota/stock/provider-provenance blockers remain as previously observed; no new live cloud
read, resource mutation, permission change or paid allocation was performed in this slice.

Still required: authenticated host enrollment/command API, concrete host execution manager with
per-allocation identities and route/artifact/secret delivery, actual disk/egress enforcement and
Linux sibling isolation, warm-host scheduling/acquisition and full physical spend accounting,
host-failure/re-attestation lifecycle, and Crusoe create/delete/child reconciliation after its
provider contracts are resolved. These components remain disabled/unimplemented rather than
being inferred from the reservation tests. Real H100 and end-to-end production acceptance remain
open.

## User-authorized local disk cleanup

User explicitly authorized removing useless disk contents during this continuation. After
confirming no host Go/Rust compiler/test process or Cargo target lock was active, removed the
inactive default Go cache and425 old test-only Rust artifact groups (7,230,785,491 logical bytes).
No native dynamic library was in those selected groups. The SDK Python native extension kept
SHA256 `ed7240893a8cd39cb2cb2f3dc9340a8c5836971486dcc09110564219765ec980`.
Model fixtures, native/library outputs, active uv cache, source, release/evidence directories,
credentials and historical cleanup-only registrations remain. Seven stopped private databases
from this task were removed after wrapper completion, retaining their logs. Free disk after
cleanup measured9.4GiB. Cleanup wrapper `sema-sdk-stale-tests-20261212` completed and settled;
the credential-free detailed receipt is `/tmp/sema-sdk-stale-test-cleanup.json`.
