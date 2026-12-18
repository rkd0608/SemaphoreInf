# 04 — Today's platform cold-start path, end to end

Read-only map of the SemaphoreInf GPU cold-start path as of 2026-12-18 (branch
`codex/cold-start-diagnosis`, HEAD `deb4a67` plus the dirty working tree). Every claim has a
file:line or doc reference. Line numbers come from the working tree, which includes uncommitted
edits to `pkg/provider/ec2prov/launcher.go`, `supply.go`, `pkg/appartifact/placement_copy.go`,
`public_import_objects.go` and `pkg/gateway/app_stream.go`.

Context on resources: the 18 Dec baseline left stage and one H100 running. A later
continuation entry (`docs/context/CONTINUATION_STATE.json` `.next_steps[0]`) records that the
user asked to tear down the Semafore stack after a Nebius suspension. Do not assume the stage
H100 still exists.

---

## 1. Headline measurements

| Run | Intent → admittable | Source |
|---|---:|---|
| 2026-12-17 prod, Nebius H100, `reality-quest-vision` (17.5 GB weights, 11.19 GB compressed image, 42 layers, 120 GiB `NETWORK_SSD`, serial weights then image) | **19 min 22 s** (1162 s) | `docs/adr/0150-cold-start-minutes.md` §Context; `docs/verification/coldstart-baseline-20261218.md` |
| ADR-150 projection after the disk and overlap fixes | **6–8 min** | ADR-150 §Consequences |
| 2026-12-18 stage, same image digest `893ad97e…`, 465 GiB `NETWORK_SSD_NON_REPLICATED`, prefetch overlap | **9 min 17 s** (557.353 s) | `docs/verification/coldstart-baseline-20261218.md`; raw timeline in `docs/verification/coldstart-baseline-20261218/final-status.json` |
| M0 H100 GPU echo (small baked image) | 106.6 s median (93.9 s VM boot and enrollment) | `docs/plan/37-instant-start.md` §1 |
| Stage CPU t3.small, Node/PHP stock AMI | ~90 s CLI → response (82 s boot, 61–64 s of it DNF) | `docs/verification/coldstart-generic-20261218.md` |

**How the 6–8 min figure was built (ADR-150 §Context, §Consequences).** Nebius Network SSD gives
15 MiB/s per 32 GiB unit, so the old 120 GiB disk delivered about 60 MiB/s. That matched the
61 MB/s weights rate. Docker 28 writes each compressed blob to a temp file and then extracts it,
so the image writes about 36 GB, or 9.5 min at 60 MiB/s (measured: 9 min 44 s). A 465 GiB
non-replicated disk gives about 410 MiB/s write and 550 MiB/s read. Assumptions behind the
projection:

| Phase | Assumed |
|---|---|
| Boot | unchanged, 1 min 42 s |
| Weights | about 1 min |
| Image | 2–4 min, overlapped with weights, limited by decompression |
| Container creation | seconds |
| App startup | unchanged, 1 min 43 s |

**Why 18 Dec missed the projection.** Image pull still took 292 s, and boot rose to 147 s. The
replica waited 239.9 s for the image after the weights had verified. The baseline doc says the
estimate "was optimistic for this run".

---

## 2. Phase sequence: owning code and measured times

Phases are listed in time order. Weights and image overlap from about t+149 s, so do not add
their durations.

| # | Phase | Owning code (file:line) | 17 Dec prod | 18 Dec stage | Source |
|---|---|---|---:|---:|---|
| 0 | Demand: an admission waiter or min_warm raises the desired replica count | `pkg/directory/appdir/refusal_demand.go:239` `desiredReplicas`; `pkg/directory/appdir/scaler_prepared.go:148` `scalePreparedWith`; scaler tick 1 s at `cmd/sema-app/durable.go:635,731` | — | — | — |
| 1 | Allocation intent and provider create | `scaler_prepared.go:245` `startPrepared` → `pkg/directory/appdir/allocator.go:394` `AllocatePreparedRevision`. Nebius: `pkg/provider/nebiusprov/launcher.go:108` `CreatePreparedRevision` (preset :135, cloud-init :148, boot disk `boot_disk.go:49` `bootDiskSpec`). EC2: `pkg/provider/ec2prov/launcher.go:287` `CreatePreparedRevision` (RunInstances form :309–330) | 1 min 42 s (~62 s Nebius provisioning, ~40 s boot, enroll) | 147.059 s | ADR-150; final-status.json `machine_boot` |
| 1a | Boot script: fetch and sha256-check the agent, then exec `prepared-worker --enroll-self` | Nebius `pkg/provider/nebiusprov/identity.go:48–98` (`--enroll-timeout 6m` :95). EC2 `ec2prov/launcher.go:176` `UserData`, :206 `agentSetup` (agent download runs in parallel with the Docker install or the `runtime-v1` marker check) | (in 1) | (in 1) | |
| 1b | Enrollment with signed identity, then join | `cmd/sema-app/prepared_worker.go:146–176`; events `challenge_issued`, `credential_redeemed`, `agent_joined` at `pkg/directory/appdir/start_timings.go:276–278` | (in 1) | (in 1) | |
| 2 | Weights: grants, then parallel ranged download, then verify | `prepared_worker.go:229–234` (AfterJoin → `prepareWorkerArtifact`); `cmd/sema-app/artifacts.go:527,539,596` (`materialize`, renewing grants :568–580); `pkg/appartifact/parallel_download.go:21` (16 streams); `pkg/appartifact/resume_download.go:40` (grant re-sign at 8 min), :188 (resumable partials) | 4 min 47 s (17.5 GB @ 61 MB/s) | 52.535 s (~334 MB/s) | ADR-150; baseline doc |
| 3 | Image prefetch from the placement mirror, starting with the weights | `pkg/agent/image_prefetch.go:84` `Start`, :118 `run` (3 attempts with 5 s backoff, 1 h cap at :22–31), :157 `Ready`; started at `prepared_worker.go:220,231–232`; the image is delivered by `pkg/directory/appdir/worker_image_pull.go:30` `deliveredImage` via `worker_enrollment.go:312`; Docker CLI pull at `pkg/agent/pull.go:46` | 9 min 44 s (serial, after weights) | 292.444 s (starts at t+149.3 s) | ADR-150; final-status.json |
| 4 | Replica slot claimed (only after the weights verify) | `pkg/directory/appdir/agent.go:361` `fillSlot`; startup budget `context.WithTimeout(health.startup_timeout_s)` at :389–392 | — | spec_validation 0.025 s | final-status.json |
| 5 | `image_pull` step: joins the prefetch, or pulls itself | `agent.go:399–402` → `cmd/sema-app/durable.go:1438` `agentPullWith` (`prefetch.Ready` :1446) | (= phase 3) | **image_pull_wait 239.869 s** | final-status.json |
| 6 | Worker configuration | `agent.go:404–420` | — | 0.179 s | final-status.json |
| 7 | Artifact verification: full re-hash before create | `pkg/agent/app_replica.go:312–321` → `appartifact.LocalStore.Verify` `pkg/appartifact/local.go:199` | 14 s | 13.874 s | ADR-150; final-status.json |
| 8 | Container creation (`docker create`, then image digest, mount, profile and GPU checks) | `app_replica.go:277` `createContainer`; digest check :380–389; profile and GPU checks :400–415 | 71 s (dirty-page flush on the slow disk) | 3.484 s (+0.03 image, +0.30 mount verification) | ADR-150; final-status.json |
| 9 | Application startup: `docker start --attach`, then poll `GET health.path` every 50 ms until HTTP 200 | `app_replica.go:204` (supervisor, Poll 50 ms), :255–258; `pkg/agent/engine_restart.go:287–312` (loop), :447 `httpHealthy` (2 s per probe) | 1 min 43 s (vLLM load and warm-up) | 97.371 s | ADR-150; final-status.json |
| 9a | Optional app warm-up POST | `pkg/agent/app_warmup.go:23` (shares the startup budget, `app_replica.go:231–235`) | not used | not used | baseline doc ("No warmup hook") |
| 10 | Gateway path probe: ready → admittable | `pkg/directory/appdir/gateway_probe.go:60` `probeIngress`, :85 `probeOne`, :129 `probeNative` | in total | 0.256 s | final-status.json |
| 11 | Admission hands the waiting session a lease | `pkg/directory/appdir/admission_wait.go`; `pkg/gateway/app_stream.go:142–156` | — | — | |
| | **Intent → admittable** | | **1162 s** | **557.353 s** | |
| | First useful output | | not measured | **not measured cleanly** (probe-script error; after the recycle: 606 ms to first bytes) | baseline doc §Useful inference |

Before intent, a fresh deploy also pays for preparation. Public import of the 17.55 GB took
476.874 s on stage (`docs/verification/coldstart-baseline-preflight-20261218.md`). API weight
preparation (ADR-141) then copies the files to the placement bucket
(`pkg/appartifact/placement_copy.go:29` `CopyBundle`, `copyParallelism = 8` at :97). Public
import now overlaps sequential scratch reads with part uploads
(`pkg/appartifact/public_import_objects.go:97–126`). This is excluded from the 557 s.

---

## 3. Subsystem notes

### 3.1 Controller scheduling and placement
- The scaler loop is `RunScaler`, `pkg/directory/appdir/scaler.go:106`. It holds the leadership
  lease and ticks every 1 s. Each tick runs `ScaleOnce` (:213), then `scalePrepared`
  (`scaler_prepared.go:141`), then per-org turns (:206), then `startPrepared` (:245).
- The demand formula (`refusal_demand.go:239–265`) is
  `max(min_warm, ceil((held + waiters)/capacity), headroom, refusal step) + replacing`.
  Admission waiters are written by the gateway for 30 s at a time (`admission_wait.go:12`).
- Prepared GPU workers use **one VM per allocation, pinned to one revision**. Releasing the
  allocation terminates the VM (`scaler.go:436` `retireAgentIfEmpty`). Workers are never kept
  idle for reuse.
- `pkg/placement/placement.go` is the pure scheduler over GPU snapshots (ADR-001), used for
  shared-host or engine placement. `gpu_placement.go:28` `rankHosts` ranks enrolled hosts.
  `HostPoolProvider` (`host_pool_provider.go:27`) is a virtual provider over separately owned
  hosts that "never terminates a VM to release a workload". This is the Plan 35/ADR-138
  warm-host path. Plan 37 §1 says it is rehearsed only on a local CPU and is not qualified on
  GPU.
- Start guards: `deferFailedStart` (ADR-144) and `deferDeadStart` (`scaler_prepared.go:251–256`).

### 3.2 GPU worker provisioning
- **Nebius**: one VM per allocation. The profile gives preset, platform, `disk_type` and size.
  Production and stage use 465 GiB `network_ssd_non_replicated` with managed encryption
  (`boot_disk.go:14–58`). The boot image is a baked Nebius compute image
  (`infra/worker-image-nebius/provision.sh`, `provision-r7-gpu.sh`). Docker is configured with
  `userns-remap`, `no-new-privileges` and CDI (`provision-r7-gpu.sh:97–98`), and only the
  platform helper is pre-pulled (`provision.sh:90`).
- **AWS EC2**: `RunInstances` sets **no `BlockDeviceMapping`** (`ec2prov/launcher.go:309–352`).
  The root volume therefore takes the AMI default (type, size and throughput are not tuned). Only
  the build executor sets gp3 40 GiB (`ec2prov/build_executor.go:96–100`). There is no
  instance-store/NVMe setup. The GPU AMI recipe (`infra/worker-ami/provision.sh`, `gpu/*.json`)
  is documented as not built for H100 (`infra/worker-ami/README.md`). The CPU runtime-only AMI
  (`infra/worker-ami/runtime-only.sh`) removes per-boot DNF. Supply: `ec2prov/supply.go:24`
  `ObserveSupply`. The image publisher rule at :246–251 accepts public AL2023 only for CPU.
- The agent binary is downloaded per release and digest-checked at every boot (both providers).
  Provision grace is 10 min for remote VMs (`durable.go:1350–1366`, flag
  `--worker-provision-grace`).

### 3.3 Disk, image, weights
- **Disk**: on Nebius the network NVMe boot disk holds everything: weights under
  `/var/lib/semaphore/artifacts` and the Docker graph. There is no local-NVMe scratch, no
  separate data disk and no tmpfs (ADR-150 rejected tmpfs).
- **Image**: Docker CLI with the overlay graph driver. No containerd snapshotter and no lazy
  pull (ADR-150 rejected stargz/SOCI "for now"). The pull is digest-pinned from the in-region
  Nebius registry mirror (ADR-112) using the VM's service-account token
  (`pkg/agent/nebius_registry.go`). The prefetch overlap is ADR-150 §Decision 2. **Not done
  yet:**
  - pigz/unpigz, `max-concurrent-downloads=6` and pre-pulled engine base layers (ADR-150
    §"Image delivery" item 3) are not in any provisioning script. A grep for
    `pigz|max-concurrent` in `infra/` found nothing.
  - `nebius_gpu_bake.py:56` `prepull_images` reads the hash-pinned `pkg/engines/catalog.json`.
    It was validated offline only (`coldstart-goals-20261218.md`).
  - The layer match shows that 40 of the app's 42 layers equal the vLLM base, leaving
    **11.19 MB** to fetch if the base is pre-baked (`coldstart-layer-match-20261218.json`).
- On direct public images the pull callback can return at once, and Docker then fetches layers
  during `create`. A near-zero `image_pull` span does not prove a cache hit
  (`coldstart-generic-20261218.md`).
- **Weights**:
  - API preparation verifies and records a receipt, then copies to each placement's own bucket.
  - The worker gets short-lived presigned grants from its placement store (ADR-112), re-signed
    at 8 min and on 403.
  - Parts are 16 MiB, fetched over 16 streams, into a resumable `.partial` with per-part
    marks, followed by a whole-file SHA-256 (`resume_download.go`, commit `4d4ec2b`).
  - Blobs are content-addressed per org (`blobPartKey(org, sha256, part)`). Within one host,
    unchanged weights are linked, not re-downloaded (Plan 37 §1).
  - **No cross-host cache and no P2P.** Org cache volumes (ADR-065,
    `pkg/directory/appdir/cache_volumes.go`) exist only as a ledger. No cloud volume has been
    created, and EC2 refuses them (`ec2prov/launcher.go:302–304`).

### 3.4 Readiness and telemetry
- **Readiness is engine-agnostic.** It means HTTP 200 on `health.path`
  (`pkg/appspec/appspec.go:40–45`, `startup_timeout_s` 1–3600), then an optional warm-up POST
  (:48–54, ADR-130), then the optional native WebSocket probe (`NativeProbe` :160–178), then
  the gateway path probe.
- **One budget**: `health.startup_timeout_s` bounds image-pull wait, verification, create and
  app start together (`agent.go:389–392`). Image time therefore eats into the app's health
  budget.
- **Per-phase telemetry exists.**
  - Replica startup phases: `pkg/appcontrol/startup.go:13–31`, recorded via
    `RecordStartupPhase`.
  - Allocation milestones: `start_timings.go:274–281` (intent, challenge, credential, joined,
    artifact grants and verified, replica claimed) and `worker_image_pull.go:15–17` (image pull
    started, pulled or failed, reported by the worker to `POST
    /v1/worker-enrollment/{id}/image_pull`).
  - Start timeline for `app status`: `start_timeline.go:11–17,45`, CLI
    `cmd/sema-app/screens_start_timeline.go`.
  - Console per-step p50/p95: `cold_start.go:46` (ADR-109).
  - Weight bytes and progress: `cmd/sema-app/worker_weight_progress.go`.
- **Missing from telemetry**:
  - inside `application_startup`: weights→GPU load, compile/graph capture, KV allocation,
    warm-up
  - inside `image_pull`: download vs extract vs CPU vs I/O
  - first useful output (TTFT/first audio frame)

### 3.5 Gateway during scale-from-zero
- Admission waits only while capacity is "coming" (ADR-090, `admission_wait.go`; outlook read
  every 500 ms; `TypicalStart` = median of recent starts, `admission_outlook.go:16–22`).
- The client's deadline comes from the `Sema-Max-Wait-Ms` header or the `sema_max_wait_ms`
  query (`pkg/gateway/app_handshake.go:55–61`), up to 24 h (`appcontrol/capacity.go:32`).
- With nothing coming, the gateway gives the controller one 3 s reaction window
  (`admission_wait.go:9`) before refusing.
- Refusals are 503 with `Retry-After` (`pkg/gateway/app_proxy.go:541–560`).
- Gateway knobs: `--admission-timeout`, `--short-wait` and `--failover-ride`
  (`durable.go:72,110–111`).
- `serveStream` (`app_stream.go:111–200`) holds the HTTP stream request during admission and
  then proxies. The dirty change (:326–328) propagates `ContentLength`.
- The session-setup trace records admission time (`setupAdmission`).

### 3.6 Scaler: scale to zero, warm floors, pools
- `scaling.min_warm` (0..max), `max_replicas` (1–64) and `headroom_percent`
  (`appspec.go:96–105`). Scale to zero is `min_warm: 0`.
- Idle retirement uses `--idle-after`, default **1 min** (`durable.go:89`, `scaler.go:117`), and
  `--retire-cooldown` 2 min (`durable.go:90`), in `scaler.go:475`/`scaler_prepared.go:296`.
  Retiring the last replica releases the VM.
- **Catalog warm floors**: `--catalog-warm-tiers`, `--catalog-min-warm` and
  `--catalog-headroom-percent` (`durable.go:107–109`; `refusal_demand.go:202–206,251–257`).
  All default to off.
- **Refusal demand**: `--refusal-demand`, `--refusal-half-life`, `--refusal-max-step`
  (`durable.go:104–106`).
- **No pre-warming on predicted demand, no standby/stopped-VM pool and no retained enrolled GPU
  hosts in production.** The host-pool path exists but is not qualified on GPU.
- **Session-level warm reuse is the default** (ADR-089): the model process stays loaded between
  sessions. This is not cold-start reuse.

### 3.7 Knob and env-var inventory (cold-start relevant)
| Knob | Where | Default |
|---|---|---|
| `health.startup_timeout_s`, `warmup.timeout_s`, `probe.timeout_s` | app spec | user-set |
| `scaling.min_warm/max_replicas/headroom_percent`, `session.idle_timeout_s` | app spec | user-set |
| `--idle-after`, `--retire-cooldown`, `--worker-provision-grace` | controller flags | 1 m, 2 m, 10 m remote |
| `--catalog-warm-tiers/-min-warm/-headroom-percent`, `--refusal-*` | controller flags | off |
| `--admission-timeout`, `--short-wait`, `--failover-ride`, `Sema-Max-Wait-Ms` | gateway / client | 0 = wait while coming |
| Nebius `disk_type`, `disk_gib`, preset | fleet catalog `providers.json`/`nebius-profile.json` (written by `infra/deploy/semafore_deploy.py release`) | prod 465 GiB non-replicated |
| `weightDownloadStreams=16`, `WorkerGrantRefresh=8m`, `copyParallelism=8`, `imagePrefetchTimeout=1h`, prefetch 3×5 s | Go constants | not configurable |
| `prepull_images` | `nebius_gpu_bake.py` plan | empty |
| `SEMA_WORKER_ARTIFACT_TOKEN`, `SEMA_API_URL`, `SEMA_NEBIUS_LAUNCH_CREDENTIAL_FILE`, `TMPDIR=/var/lib/sema-artifact-import` (API import scratch, stage drop-in) | env | — |
| `CatalogColdStartSeconds = 1200` | `catalog_start.go:21` | used for loss-cap estimates |

---

## 4. Gaps

1. **Image delivery is the largest phase** (292 s). The work is: pre-bake engine base layers
   (11 MB remainder), pigz, concurrent downloads, and a split download/extract measurement. The
   options are lazy pull or a snapshotter, retained-host layer cache, or containerd. All are
   unbuilt.
2. **Provisioning is 147 s** and has no retained or stopped-VM pool. The GPU warm-host path is
   unqualified.
3. **App init is 97 s** and is opaque. There is no **kernel/compile cache handling**: a grep for
   `TORCHINDUCTOR|VLLM_CACHE_ROOT|TRITON_CACHE|CUDA_CACHE` in pkg/cmd/infra found nothing. Each
   fresh VM recompiles and re-captures graphs. There is no process snapshot (ADR-127 is not
   built; Plan 37 is not adopted).
4. **Readiness is engine-agnostic.** A single HTTP 200 and one shared timeout give no engine
   phase reporting (load, compile, graph capture, warm-up) and no first-useful-output
   milestone. The baseline could not measure clean first useful output.
5. **The weights path re-hashes 17.5 GB twice** (on download, and again in
   `artifact_verification` for 14 s). There is no cross-host cache or P2P, and cache volumes
   are unbuilt. The replica slot claim waits on weight verification.
6. **The startup budget is shared**, so a slow image pull can fail a healthy app's
   `startup_timeout_s`.
7. **EC2 GPU root disk is untuned** and has no H100 AMI.
8. **Billing**: per ADR-152 the cold start is Semafore's cost, but the loss-cap estimate is
   hard-coded at 20 min (`catalog_start.go:21`) and is stale against the 9.3 min measured.

## 5. Where an engine artifact contract would plug in

- **Image layer**: `pkg/engines/catalog.json` (ADR-149: apps name an engine ref, not a digest)
  feeds `nebius_gpu_bake.py` `prepull_images`. A contract could declare base-layer digests so the
  worker image or a retained host carries them. Plug point: `deliveredImage`
  (`worker_image_pull.go:30`) and `ImagePrefetch.Start`.
- **Compiled artifacts**: a contract could declare compile and graph cache directories and keys
  (GPU type, driver, engine version and model hash). The obvious hook is the weights pipeline:
  ship them as a second artifact bundle through the same grant and verify path
  (`artifacts.go:596` `materialize`, `appartifact.LocalStore`), mounted read-only beside the
  weights (`app_replica.go:321`). Writes would go to a per-replica scratch that is optionally
  uploaded after the first successful start.
- **Readiness**: a contract could add engine phase reporting (load, compile, capture, warm) and
  a useful-output probe. Hooks: `appspec.Warmup`/`NativeProbe`, new `appcontrol.StartupPhase`
  values (`startup.go`), and `RecordStartupPhase` into the existing start timeline and console
  p50/p95. This stays optional, per the user's black-box rule in
  `coldstart-goals-20261218.md` and ADR-056: there are no app names in scheduling or launch
  logic.
- **Placement**: contract metadata (compressed bytes, weight bytes, GPU count) could feed
  `desiredReplicas` and warm floors, or a retained-host matcher (`rankHosts`), so cache-hit
  hosts are preferred.

## 6. ADR-152 pricing assumptions (`docs/adr/0152-model-catalog-revisions-licences.md`)

- **Formula (§6.2)**:
  - `cost/session-min = gpu_hourly × gpus ÷ (60 × sustainable_sessions × planned_utilisation)`
  - `price = cost ÷ (1 − margin)`
- **Planned utilisation**: **50 % for scale-to-zero previews, 40 % for warm pilots**. It is
  stated on the price record and revisited monthly against cost attribution.
- **Margins**: previews 50 % target with a 40 % floor; tuned ≥ 70 %; company ~60 % blended.
  Never priced below cost.
- No reviewed H100 cost exists yet, so no price can be published.
- **Billing unit**: per connected minute, billed per second
  (`floor(seconds × micros_per_minute / 60)`). The price is frozen at admission.
- **Cold start is not billed to the session.** Plan 39 says "Queueing, warm-up and failed setup
  are free". Session billing starts at the first upstream frame, `session.created`.
- **Dedicated GPU apps** are charged per GPU-second "from replica ready to allocation release"
  (`pkg/directory/appdir/compute_billing.go:15–16,258–260`). Provisioning, pull and init before
  ready are not charged.
- **Loss cap (§6.4)**: scale-to-zero cold starts and idle time are Semafore's loss. Caps are
  $300 per preview model per month and $2,000 across all previews, with an alert at 80 %.
- Past the cap a model becomes `start_on_request: true` and keeps no idle replica. A session
  queues a start through the ADR-090 admission wait.
- There is a 30-day revenue review. Warm pilots are approved separately and sit outside the
  cap.
- Implemented in `catalog_loss_cap.go` and `catalog_start.go`. Each start is pre-charged
  `gpu_hourly × gpus × 1200 s`.
- **Warm floor definitions**:
  - previews scale to zero except pilots (§6.1 table; Plan 39 "Warm replicas only for pilots")
  - `scaling.min_warm` = replicas kept running with no sessions
  - controller `--catalog-min-warm`/`--catalog-headroom-percent` apply a floor to live paid
    catalog models in the named tiers
- Plan 39 notes that one idle 2×H100 pilot costs about $4,400/month at ~$3/GPU-h. Plan 39 B6
  and its risk table: "scale-to-zero previews are unusable while cold start is ~20 min".
- Interaction: at 9 min (or a 6 min target), each cold start burns about 9 GPU-minutes that no
  one pays for. At about $3/GPU-h that is about $0.45 per 1-GPU start, against the $300/month
  cap, so roughly 650 cold starts per model per month before start-on-request. The loss-cap
  estimator still assumes 20 min.
