# Plan 38 — Multi-GPU replicas as a first-class, qualified shape

Status — **adopted by the user 2026-12-16 ET** (design in §1; M1 done and M2 preflight done locally the same day, see §3). User direction, 2026-12-16: Semafore will run real
customer workloads, so multi-GPU replicas are expected most of the time and the whole platform must
be tight and solid for them, not only cold start ([Plan 37](37-instant-start.md)). This plan is
platform-wide. It builds on [ADR-138](../adr/0138-provider-host-capacity-and-workload-placement.md)
and [Plan 35](35-provider-hosts-and-workload-allocations.md) and pulls the single-host part of
[Plan 31 M8](31-scale-and-robustness.md#m8--large-models) forward. No paid run is authorized here.

## 1. Design

1. **The machine is an 8-GPU host** (ADR-138, Plan 35). 8-GPU SXM boxes are usually the cheapest
   per GPU and carry NVLink/NVSwitch. Single-GPU VMs stay supported but are not the design point.
2. **A replica is one container with a GPU set of 1, 2, 4 or 8 GPUs on one host.** The set is
   allocated all-or-nothing inside one NVLink/NVSwitch (or PCIe/NUMA) domain. Health, recycle,
   release, metering, snapshot and cold start treat the set as one unit: any device fault fails the
   replica.
3. **Apps declare their count; 1 is the default** when a GPU type is given without a count
   (current `--gpu TYPE` behavior). Many realtime voice models fit one H100; world and large omni
   models need 2–8. The platform never adds GPUs a model did not ask for.
4. **Every size works correctly before any size gets fast paths.** Plan 37 fast paths are
   qualified per size.
5. **Multi-node is a separate, later primitive**: a group of replicas started and failed together
   (gang), with IB/EFA networking. It needs its own ADR and is started when a customer model needs
   more than 8 GPUs. This mirrors Modal: N GPUs per container first, clustered multi-node years
   later (from public docs, not re-checked 2026-12-16).

## 2. Where we are (audit, 2026-12-16)

Three read-only audits of SemaphoreInf and semafore-engines; the highest-severity claims were
re-checked in source. Summary: **the data model, quotas, cost attribution and the low-level replica
code already handle N GPUs; nothing that runs on a real host does.**

| Area | State | Severity |
|---|---|---|
| Spec, quotas, GPU-seconds × count, host cost share | Correct for N (`appspec.go`, `org_fleet_limits.go`, `costs.go`, `host_accounting.go`) | — |
| Replica launch | Exposes N UUIDs (`--gpus device=…`), checks the set after create; per-GPU idle baseline and release over the whole set (`app_replica.go`, `engine_restart.go`) | — |
| Dedicated (prepared) worker | Preflight refuses multi-device profiles; slot hard-coded to 1 GPU; an 8-GPU VM fails "extra devices" (`worker_preflight.go:181-191`, `prepared_worker.go:249-254`) | **blocks** |
| Provider supply | No multi-GPU preset anywhere (all `1gpu-16vcpu-200gb`, `p5.4xlarge`, `g6.xlarge`); Scaleway/DigitalOcean enforce count 1; Crusoe is observation-only; shared host pools are Nebius-only | **blocks** |
| Host images | No NVIDIA fabric manager, NCCL or IB stack in any image (`infra/worker-ami`, `infra/worker-image-nebius`); GPU profiles describe one device | **blocks** (SXM CUDA init fails without fabric manager) |
| Preflight and host qualification | Probes each GPU alone; never all N in one container; no CUDA-init, NCCL all-reduce, P2P or topology check; qualification requires a one-GPU probe (`host_qualification.go:60`) | **unsafe** |
| GPU-set choice on shared hosts | `ORDER BY gpu_uuid LIMIT n`: atomic but topology-blind (`worker_hosts.go:422`) | wrong placement |
| Host choice and acquisition | First-fit by creation time; retries the same host on GPU shortfall; no reservation for a pending large request, so 1-GPU replicas can strand an 8-GPU request (`host_pool_provider.go:206-263`, `host_acquisition.go`) | blocks at scale |
| Health while serving | Readiness is one HTTP check; the GPU watchdog exists but is wired nowhere and has no production health source (`pkg/agent/watchdog.go`); no Xid/ECC/NVLink/fallen-off-bus detection; a dead rank can leave the engine hung on NCCL | **unsafe** |
| Bad-device handling | `app_host_devices` has no health/state column; a failed GPU can be reallocated; quarantine is host-level, only on lease expiry | **unsafe** |
| GPU metrics | Sampled per nvidia-smi index, not UUID; not attributed to a replica's set; util/mem/temp/power only; a lost GPU silently stops sampling (`gpu.go`, `agent_gpu.go`) | degrades |
| Container profile | No memlock ulimit, no device allowlist (blocks IB later); PID limit 4096 counts threads (tight for 8 ranks on 100+ core hosts); `CUDA_DEVICE_ORDER` unset; stop grace 5 s and 60 s baseline wait fixed regardless of GPU count | unsafe / degrades |
| Validation harness | Gates hard-code `count == 1` (`gpu_workers.py:118-123`, `raw_container.py`); fixtures are 0.5B–4B, TP=1 only | blocks qualification |
| Engines | Every first-party app declares 1×H100; first multi-GPU runner not built; Qwen3-Omni O2 (2×H200, 112.6 GB peak) is built, not run; Matrix-Game 3.0 deferred because it needs 8+1 GPUs | demand exists, not met |
| Customer docs | Promise `gpu.count` 0–8 with no qualification caveat (`docs-site/src/pages/app-json.mdx`) | **overclaims** |
| Tests | No test reserves > 1 GPU for one replica on a shared host, packs mixed sizes, or meters N > 1 end to end | gap |

## 3. Work, in order

Local milestones are free and start on adoption. M6 is the only paid step and needs its own exact
cost approval.

| # | Milestone | Deliverable | Pass |
|---|---|---|---|
| M1 | **Correct on paper** (local) | Prepared worker attests and serves an N-device slot; one consistent max (8) across spec, agent and host code; container profile scales PID limit, `/dev/shm`, stop grace and release wait with GPU count and sets `CUDA_DEVICE_ORDER=PCI_BUS_ID`; docs say which sizes are qualified (none yet beyond 1) | unit and integration tests for N-GPU reservation, quota, metering and release; docs no longer overclaim |
| M2 | **Host readiness** (local, then in M6) | 8-GPU host image with driver-pinned fabric manager and NCCL; GPU profile for N devices; preflight that checks fabric manager, initializes CUDA on all N GPUs in one container, runs an NCCL all-reduce and P2P bandwidth check, and records topology (`nvidia-smi topo -m`) in the inventory; N-GPU qualification probe | refuses a host with fabric manager down, a missing NVLink, or low all-reduce bandwidth; passes a good fixture |
| M3 | **Placement** (local) | Topology-aware GPU-set choice; best-fit host choice; a held reservation for pending large requests so small replicas cannot strand them; no retry loops on GPU shortfall | simulated 8-GPU hosts with mixed 1/2/4/8 demand: no stranding while capacity exists, sets always inside one domain |
| M4 | **Health and failure** (local) | Per-UUID health from NVML/DCGM (Xid, ECC, retired pages, NVLink errors, lost device) wired into the watchdog; device state and quarantine in `app_host_devices`; any device fault fails the whole replica, releases the rest of the set after verification, and keeps the bad device out; samples keyed by UUID and attributed to the set | fault-injection tests: one GPU of a set fails → replica replaced elsewhere, device quarantined, session ended with a clear reason |
| M5 | **Supply** (local) | Nebius 8-GPU preset and shared-host pool; EC2 `p5.48xlarge`; Crusoe create per ADR-138 | catalog and launch tests per provider; capacity reads recorded |
| M6 | **Qualification** (paid) | One 8-GPU H100/H200 host: GPU echo at 1/2/4/8; vLLM TP=2/4/8; Qwen3-Omni O2 on 2 GPUs through the platform (first real multi-GPU engine run); mixed-size packing; fault injection (kill a rank, fail a device); metering and release checked; 30 starts per size | per-size pass/fail with receipts; a size is "qualified" only after it passes |
| M7 | **Product** | Console shows the app's GPU count and per-device health; harness fixtures and campaign rows with TP > 1; Plan 37 cold-start gates run per size | docs list exactly the qualified sizes and providers |

**M7 status, 2026-12-16 ET (done locally; only 1 GPU is qualified until M6 runs):**
- Console: the worker API (`ConsoleWorker.devices`, from `app_host_devices`, scoped to the org's
  listed workers) returns each held GPU's health, reason and change time. The worker page lists
  the set by device index, marks a quarantined GPU "Out of service" with its fault in words
  (Xid, ECC, row remap, NVLink, lost) and shows a notice. The worker list flags failed GPUs. The
  app overview shows the per-replica set ("2 × H100 each"). A worker with no device list
  shows health "—", never "Healthy". Old responses without devices, uuid or spec_summary parse.
- Harness: `infra/validation/multi_gpu_campaign.py` holds the per-size fixtures (GPU echo and the
  vLLM fixture at TP = set size), the raw baseline for a set (named devices, shared memory
  16 GiB per GPU as `gpuSetShmMB`, TP flag) and the M6 matrix. Each size gets echo, release, T1
  and T0 cold-start rows. vLLM TP=2/4/8 each run both arms. The matrix also has Qwen3-Omni O2 on
  2 GPUs, 4+2+1+1 packing and two fault rows. `llm_fixture.py` and `raw_vllm.py` are pinned by
  frozen plans and are unchanged. The set commands are derived from them with checked edits
  that refuse if the pinned shape moves, and the 1-GPU commands are the pinned ones exactly.
- Plan 37 cold-start gates run per size: T1 needs 30 starts per size; T0 is reported, never
  gated. `qualified_sizes` qualifies a size only when every gated row passed with its full
  start count, and fails closed on missing, failed or malformed results.
- Docs: app-json and scaling state "Qualified so far: 1 GPU per replica (H100 on Nebius)." A test
  holds them to `QUALIFIED`, which cites the M0 GPU rows. M0's open platform failures (P5, P7,
  P8, gateway kill) are tracked in that campaign file and do not limit the 1-GPU shape.
- Returning a GPU to service (migration 0102, `host_device_clear.go`): an operator runs
  `sema-app gpu-device list` and `sema-app gpu-device clear --host --gpu --operator --reason`
  (API `GET /v1/operator/gpu-devices`, `POST /v1/operator/hosts/{host}/gpus/{uuid}/clear`, admin
  credential). Only a quarantined GPU that no allocation or open assignment holds may be
  cleared. It moves to `clearing`, still never reserved and still counted out of service. The
  host agent confirms in its health loop, after its fault reports are accepted: a clearing GPU
  that faults now is reported again (which quarantines it again); the others are forgotten on
  disk, then in memory, then confirmed `healthy`. So the record never says healthy while the
  agent would still excuse the GPU from cleanup. Every step (quarantined, clear_requested,
  cleared) is in `app_host_device_events`, which a trigger keeps append-only, with the actor and
  the API request ID; asking again while clearing is recorded too. The operator name is
  self-declared under the shared operator credential. The agent cannot prove the GPU is sound (a
  past Xid is invisible to its probe), so the operator's reason is the evidence. The console
  labels a clearing GPU "being returned to service". An agent older than this change never
  confirms, so its GPUs stay `clearing` (out of service) until it is updated; there is no revert
  to quarantined yet.
- Raw baseline on the whole machine: `raw_container.py --mode vllm --gpu-count 8` freezes the
  8-GPU H100 preset at TP=8 (a smaller TP is allowed but must be named; echo stays one GPU;
  a 1-GPU plan runs the pinned `raw_vllm` command without the new module). The plan pins
  `multi_gpu_campaign.py` and runs its set command. It requires a bake whose receipt records
  `gpu_count: 8`. 1-GPU plans validate as before. Open: `nebius_gpu_bake.py` bakes and checks
  one GPU only; an 8-GPU bake needs the M2 host-image pins (fabric manager, nccl-tests), which
  need approved downloads. Any raw plan frozen before this change must be frozen again
  (teardown-only still works).

**M5 status, 2026-12-16 ET (done locally; Crusoe stays disabled):**
- Nebius: a profile's preset must name the GPU count it declares (`8gpu-128vcpu-1600gb` is 8; a
  CPU preset is 0), and a reviewed `compute.instance.gpu.*` quota must spend exactly that many
  units per worker. The staging catalog generator accepts the whole-machine H100 preset
  (`gpu-h100-sxm`, `8gpu-128vcpu-1600gb`) with cap 1 only; single-GPU shapes are unchanged.
- EC2: supply already reads the type's GPU count against the profile; a new test proves a
  whole `p5.48xlarge` (8 H100, 192 vCPU) counts its P quota in vCPUs and refuses a profile
  declaring 4 of its 8 GPUs.
- Crusoe: `crusoeprov.HostAdapter` is the first `appdir.HostMachineAdapter`. It creates one
  whole VM per host against the documented v1 API (docs.crusoe.ai/api, createInstance and
  deleteInstance, read 2026-12-16), named `sema-<host ID>` because the create takes no
  labels. A create first reads the complete VM inventory, so a retry or a lost reply never makes
  a second VM. Observation adopts exactly one VM with the host's name, product, location and
  one private-only NIC; an in-progress create with no VM is unknown, a failed one an error.
  Termination deletes only that VM and refuses one carrying any disk beyond its boot disk.
  `ValidateLaunch` refuses without an injected boot-image proof, and nothing registers the
  adapter, so Crusoe stays disabled under ADR-138 (GPU quota zero, provenance unresolved).
  Tested against a stateful fake of the documented endpoints only; unverified live: whether
  names are unique per project, and whether a create that names no public address yields a
  private-only NIC (a public VM is refused, not adopted). Not built: the host bootstrap
  (startup script), factory and registry wiring, and enrollment observer.
- **Crusoe review fixes (go-reviewer, 2026-12-16):** create also refuses without an image
  proof; only a `STATE_RUNNING` VM is adopted; a VM refused for a public address is found and
  deleted by name, since it was never bound; a VM gone from the complete inventory is
  `ErrHostGone`, so a lost delete reply is retried safely; a startup-builder error is not
  passed through. Still open, each to check live before enabling:
  - name uniqueness is not guaranteed by the API; the acquirer calls create once per host
    (the durable issued marker), and two VMs under one name stop adoption and deletion;
  - whether omitting the address list yields a private-only NIC;
  - delete is read-then-act, so a disk attached between the check and the delete goes with it;
  - adoption checks name, product, location, state and NIC, not image, key or IB partition;
  - an inventory reply that omits `items` for an empty project is refused, which would block
    the first create;
  - whether the 8-GPU product lists local NVMe as extra disks, which would make termination
    refuse every VM.
- No capacity read was taken (no paid or provider call in M5).

**M1 status, 2026-12-16 ET (done locally; race suites pass except two known failures unrelated to GPUs):**
- The prepared worker attests each device of an N-GPU profile, then starts one container
  with the whole set and requires it to see exactly those GPUs. It then serves one slot with
  `GPUCount = N`.
- `appspec.MaxGPUsPerReplica = 8` now bounds the spec and host demand (`EnsureHostCapacity`
  had allowed 16). `agent.MaxGPUs = 16` stays as a separate bound on devices per host.
- Default PIDs are 4096 per GPU. The default `/dev/shm` cap is 16 GiB per GPU, still at most a
  quarter of memory. Operator-set values are unchanged.
- A dedicated worker refuses a profile above 8 GPUs, because no spec could ever be placed on
  it.
- The preflight budget is 45 s plus 10 s per extra GPU. The boot retry window holds at least
  two attempts. One GPU keeps the qualified 45 s attempt and 2 minute window.
- Stop grace is 15 s for a set and 5 s otherwise, inside the 90 s stop and release allowance.
  The `docker stop` call is bounded at the grace plus 30 s.
- `CUDA_DEVICE_ORDER=PCI_BUS_ID` is set unless the app sets it.
- The baseline release wait stays 60 s, because one sample covers every device of the set.
- Postgres tests cover:
  - whole-set reservation: racing 4-GPU replicas on an 8-GPU host place exactly two disjoint
    sets;
  - whole-set release;
  - N GPU-seconds per second in metering.
- Quota and price already multiplied by count.
- The customer docs now say only one-GPU replicas are qualified.

Not in M1: the host qualification probe still uses one GPU, and placement is still in UUID
order. These belong to M2 and M3.

**M2 status, 2026-12-16 ET (preflight and enrollment done locally; host image pins open):**
- A multi-GPU GPU profile must now pin three fields:
  - `interconnect`: `nvswitch` or `pcie`.
  - `collective_probe_image`: a digest-pinned image, pre-pulled, with nccl-tests'
    `all_reduce_perf` on its PATH.
  - `min_all_reduce_bus_gbps`.
- A one-GPU profile must leave these fields out, so its contract is unchanged.
- After the whole-set container check, the preflight
  (`cmd/sema-app/worker_set_readiness.go`) refuses the host unless:
  - on `nvswitch`, every GPU's fabric registration is `Completed`/`Success` in
    `nvidia-smi -q`. A fabric manager that is down or at a different version from the driver
    fails here.
  - on `nvswitch`, every pair is NV# in `nvidia-smi topo -m` and OK in `topo -p2p r`.
  - on every multi-GPU host, a 1 GiB `all_reduce_perf` across the whole set, in one container
    injected as a replica is, verifies its results and reaches the floor.
- The preflight budget adds 30 s for these checks.
- The measured topology is enrolled with the host as `gpu_topology` in `HostInventory`. It
  records:
  - the interconnect;
  - the UUIDs in nvidia-smi index order;
  - the link matrix;
  - the all-reduce bus bandwidth.
- Enrollment requires `gpu_topology` for a multi-GPU host and refuses it for a one-GPU host.
  Because the field is omitted when empty, one-GPU inventory digests are unchanged.
- The topology is stored with the enrollment inventory (jsonb), so no migration was needed.
- Retained-host qualification accepts a probe of 1 to min(host GPUs, 8) GPUs.
- Fixture tests inject each fault:
  - one GPU's fabric not registered;
  - one PCIe pair;
  - one pair without peer access;
  - low bandwidth;
  - wrong all-reduce results.
- The parser fixtures follow nvidia-smi and nccl-tests output shapes. They have not been
  captured from a real 8-GPU host; M6 captures that output and corrects the fixtures if they
  differ.

Review notes:
- A multi-GPU host enrolled before M2 has no `gpu_topology` and must re-enroll. None exist,
  because no multi-GPU profile was ever baked.
- On restart the host reuses its enrolled inventory, so the stored topology is from first
  enrollment. The preflight floor still gates every boot.
- NCCL log lines on stdout are ignored. A NaN or infinite bandwidth is refused.

Still open in M2:
- **Host image.** The image needs `nvidia-fabricmanager` at exactly the driver version
  (575.57.08). It also needs the nccl-tests probe image, built from a digest-pinned CUDA base
  and pre-pulled. Both must be pinned by URL and SHA-256 like the driver in
  `infra/worker-ami/gpu/artifacts.json`. That needs the artifacts downloaded and hashed, with
  approval.
- **An 8-GPU profile for an NVSwitch host.** It needs a measured bandwidth floor, which M6
  sets from the first real run.

**M3 status, 2026-12-16 ET (done locally; held reservations rejected by simulation):**
- **Set choice on a host** (`pkg/directory/appdir/gpu_set_choice.go`).
  - Reservation reads the topology the host enrolled with and scores every candidate set by:
    1. the farthest link inside the set;
    2. the best set the remaining GPUs could still form at the next power-of-two size;
    3. how tight the rest stay;
    4. device order.
  - On a two-socket PCIe host, 2-GPU replicas fill switch pairs, even when nvidia-smi index
    order differs from UUID order.
  - On NVSwitch every pair ties, so it takes the first free GPUs in device order.
  - A host without a topology (one GPU) keeps UUID order.
  - Scoring is exact. Only the tightest sets are scored further, and the remaining-set quality
    uses branch and bound.
  - Worst case on 16 GPUs is about 1 ms, or 20 ms under `-race`, inside the host-locked
    transaction.
- **Host choice** (`gpu_placement.go`).
  - Best fit: a set goes to the ready host with the fewest free GPUs that still fits it, so
    whole hosts stay whole for large sets.
  - A GPU, CPU, memory or disk shortfall moves on to the next host. Only a port race retries
    the same host, where before every shortfall retried it 8 times.
  - A Postgres test through the real host pool checks that a 2-GPU set goes to a 2-GPU host,
    not the first-created 8-GPU host.
- **Simulation** (`TestMixedDemandSimulationDoesNotStrandLargeSets`).
  - Setup: six 8-GPU PCIe hosts, mixed 1/2/4/8 demand, 20 seeds of 4000 arrivals and
    departures.
  - Every set is as tight as its host allows, and no request is refused while a host fits it.
  - 8-GPU sets refused while 8 GPUs were free in total: first fit 2161, best fit 1921 (-11%).
- **Held reservations were not shipped.** Holding the host closest to fitting a waiting large
  set, so smaller sets skip it, made stranding worse:
  - all sizes: 1997 stranded, and about 4,300 smaller requests refused while room existed;
  - 8-GPU holds only: 2184 stranded, and about 3,700 smaller requests refused.

  A hold keeps freed GPUs idle while new large requests land elsewhere. Revisit with real
  demand traces, or with a queue of waiting requests, before adding them.
- Fragmentation that best fit cannot avoid is left for capacity: acquisition already adds a
  host when nothing fits.
- Review notes (go-reviewer, 2026-12-16): no critical or high findings; two low ones are kept as
  documented limits. Best fit ranks only the 257 oldest ready hosts per pool, as the candidate
  query did before. A multi-GPU host whose enrollment row is not readable (re-enrolling, or the
  trusted-inventory path, which carries no topology) falls back to UUID order, not a refusal.

**M4 status, 2026-12-16 ET (done locally; real nvidia-smi and kernel formats verified only in M6):**
- **Probe** (`pkg/agent/gpu_health.go`). Each hard fault is read per GPU UUID, and one reading is
  enough, with no hysteresis:
  - `lost`: an enrolled GPU is missing from nvidia-smi;
  - `ecc_uncorrected`: volatile uncorrectable ECC errors;
  - `row_remap_failure`, `row_remap_pending`, `retired_pages_pending`;
  - `xid_<n>`: fatal Xids (48, 64, 74, 79, 95, 119, 120) from the kernel log, mapped by PCI
    bus to the UUID;
  - `nvlink_down`: on NVSwitch hosts, an inactive or missing NVLink.

  Application Xids (13, 31, 43) are not device faults, and neither is 94 (contained ECC; a
  pending row remap is read separately). A reading the probe cannot parse is an
  error, never "healthy". An unreadable tool is a collector outage, not evidence. The kernel
  log is primed on the first check, so an Xid logged before the agent started is not reported.
  Persistent faults are read again on every check.
- **Reporting** (`pkg/sharedhost/health.go`). The host supervisor checks once before its first
  dispatch, then every 15 s off the lease-owning loop. It reports each fault through
  `POST /v1/host-enrollment/{host}/device-faults` until accepted, then never again.
- **Failure** (`pkg/directory/appdir/host_device_health.go`, migration 0101):
  - the GPU is quarantined in `app_host_devices.health` and keeps its first reason, across host
    epochs;
  - every replica holding it is lost, its sessions end as `gpu_fault`, and its worker is marked
    for release (`release_reason=gpu_fault`);
  - the scaler's operator-release path retires the worker and starts a replacement;
  - the rest of the set returns only through the host's verified cleanup, which may excuse a
    quarantined GPU from the idle baseline and no other;
  - quarantined GPUs are excluded from set choice, best-fit counts and `ready_free_gpus`
    (reported as `quarantined_gpus`).
- **Cleanup readers** pass `--id=<owned GPUs>`, so a lost sibling GPU cannot fail the rest of
  the set's check.
- **Samples** carry the UUID. A shared-host replica samples only its own set, where before it
  reported every GPU on the host.
- **Tests**:
  - the fault-injection Postgres test: one GPU of a 2-GPU set faults, then the session ends as
    `gpu_fault`, the replica is lost, the worker is picked up for release, the set is held until
    cleanup, a healthy GPU cannot be excused, and 7 healthy GPUs hold 3 sets without the bad
    one;
  - probe fixture tests for each signal, including partial output when a GPU is lost;
  - supervisor tests: reports go out before dispatch, refusals are retried, and an accepted
    fault is sent once.
- **Deferred**:
  - clearing a quarantined GPU (operator action, M7 console);
  - gray signals (correctable ECC bursts, wedged utilization) stay with the unwired watchdog;
  - a hung NCCL rank with no device fault is caught only by readiness;
  - dedicated (prepared) workers do not run the probe yet.
- **Review fixes (go-reviewer, 2026-12-16):**
  - a failed or empty `nvidia-smi nvlink --status` is an outage, not `nvlink_down` on every GPU;
  - when a lost GPU blanks the bulk query, each enrolled GPU is queried on its own (`--id`), and
    one that still cannot be read while another can is `lost`;
  - the kernel log is read even when the query fails;
  - the set sampler is scoped with `--id`;
  - faults are kept in `<state>.gpu-faults`, so a restarted agent still excuses a GPU seen
    faulting only as an Xid;
  - a refused fault batch falls back to one GPU per report, so one refusal cannot block the
    rest.
  - Still open:
    - the local fault set and the reporter's sent set are never cleared, which must change when
      operator clearing is added;
    - real nvidia-smi formats for lost GPUs, remapped rows and NVLink status are checked only in
      M6.

Multi-node (gang replicas, IB/EFA, memlock and `/dev/infiniband` allowlist, group recycle) stays in
Plan 31 M8 with its own ADR.

## 4. Effect on other plans

- **Plan 37 (Instant Start)**: G1 depends on M1–M3; G4 snapshot tests run per size after M6.
- **Plan 35**: M2–M5 complete its H2 "multi-device worker execution" and same-org packing.
- **Plan 31 M0/M3 harness**: the `count == 1` gates become per-size rows after M1.
- **semafore-engines**: first multi-GPU runner (Qwen3-Omni O2, later world models) is the M6 workload.
- **Cost**: idle and warm numbers scale with GPU count (an idle 8×H100 host ≈ $36/h at $4.50 per
  GPU-hour); pilot pricing must cover reserved multi-GPU capacity.

## 5. Open decisions for the user

1. Adopt this plan and its design (8-GPU hosts, 1–8 GPU sets per replica, declared count with
   default 1, multi-node later).
2. Order against Plan 37: recommended M1–M4 before Plan 37's G2–G5, because fast starts on an
   unsafe multi-GPU path would not be worth publishing.
3. Which design-partner models set the first qualified sizes (for example 2×H200 for an omni
   model, 8×H100 for a world model).
