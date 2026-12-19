# ADR-153 track B: implementation note (2026-12-18)

Branch `claude/coldstart-track-b-224292`, cut from `checkpoint/2026-11-08-black-box-platform`
(5fc1841). Code and offline tests only: no paid bake, stage deployment or GPU run. Nothing
here is a measured cold-start claim.

## What is built

### 1. Startup cache (report §6.2)

- **Spec** (`pkg/appspec/startup.go`): an optional `startup` block. Every field is optional, so
  specs without it keep their digest (ADR-056 black-box contract).
  - `cache.path` (default `/semaphore/cache`), `cache.capture` (`after_ready` | `never`),
    `cache.max_bytes` (1 MiB to 64 GiB, default 10 GiB), `cache.no_default_env`.
  - `phases` (`stdout`), `progress_timeout_s`, `image_timeout_s`.
  - Validation refuses an empty block, relative or reserved cache paths (`/proc`, `/etc`,
    `/usr`, `/semaphore/artifacts`, bare `/tmp`, ...), and timeouts outside their bounds.
- **Key** (`pkg/agent/startup_cache_key.go`): sha256 over format version 1, image digest,
  revision config hash (command, env, GPU block, cache path), weights artifact digest, GPU name,
  compute capability, SM count, GPUs per replica, driver version, and the host CPU architecture
  and model (CPU-side compiled code such as inductor's C++ kernels). A GPU fact the agent cannot
  read gives no key: the start is a miss, never a load of a cache built for other hardware.
  A mixed GPU set also gives no key.
- **Archive** (`pkg/agent/startup_cache_archive.go`): a zstd tar whose first entry is a hash
  manifest. Capture walks the directory through `os.Root` without following links, leaves out
  any name extraction would refuse (so a registered archive always restores), refuses anything
  over the cap before reading it, and re-hashes each file to detect changes mid-copy.
  Extraction writes only regular files and directories, in manifest order, with exclusive
  create under `os.Root`, checks every hash and leaves the tree writable (0777/0666, since the
  container user is unknown and Nebius Docker uses userns-remap).
- **Restore and capture** (`pkg/agent/startup_cache.go`, `app_replica_startup.go`):
  `StartupCaches.Prepare` looks up the key, reuses a host-local archive after verifying it,
  otherwise fetches into a temporary file of its own (so replicas restoring one archive at once
  never write one file) and extracts from that open file. Only an archive that extracted to the
  registered manifest is renamed into `archives/` for reuse. Archives unused for 24 h and
  abandoned fetches older than 1 h are pruned. The directory is bind-mounted
  (non-recursive) at `cache.path`. `verifyContainerProfile` allows a writable bind only at the
  declared cache path. Default library cache variables (`SEMAPHORE_CACHE_DIR`, `XDG_CACHE_HOME`,
  `TRITON_CACHE_DIR`, `TORCHINDUCTOR_CACHE_DIR`, `VLLM_CACHE_ROOT`,
  `FLASHINFER_WORKSPACE_BASE`, `CUDA_CACHE_PATH`) are set only where the spec leaves them unset,
  and not at all with `no_default_env`. `AppReplica.CaptureStartupCache` archives a miss once,
  under the size cap, and stores it under the key. Closing the replica cancels a running
  capture. A start whose restore failed may capture a replacement for exactly the archive that
  failed, so a broken cache does not stick. Every failure degrades to an unmounted start with a
  recorded reason.
- **Directory** (`pkg/directory/appdir/startup_cache.go`, migration `0128_startup_caches.sql`):
  table `app_startup_caches` keyed by (org, cache key). Lookup reads the agent's own org first,
  then only rows marked `catalog`: registered by a catalog revision's app (in
  `catalog_revisions`) of the catalog owner org, not by the owner's other apps. The first
  registration of a key wins and reports whether it registered; a replacement must name the
  archive registered now. Every call is fenced on the replica's agent id and epoch. The
  operator removes caches with `sema-app startup-cache-purge --org <org> (--key <key> | --all)`
  (`SEMA_APP_DSN` from the environment).
  `RecordStartupCacheOutcome` writes `startup_cache = hit|miss|captured` to
  `app_replica_timeline` (the migration extends its kind check).

### 2. GPU facts

`GPUReading` (agent and directory) now carries `compute_cap` and `sm_count` besides name, UUID
and driver. Compute capability comes from `nvidia-smi --query-gpu=uuid,compute_cap` (cached, with
retry). SM count comes from a table keyed by name and compute capability (H100 SXM 132, H100
PCIe 114, A100 108, L4 58, L40S 142, A10G 80, ...). Unknown GPUs report 0, which leaves the cache
unkeyed. The directory validates both fields.

### 3. Readiness

- `Spec.StartupBudgets()` splits the image budget (`image_timeout_s`) from the app budget. The
  directory agent runs the pull under the image budget and the whole start under image + app
  limit + 5 min.
- With `progress_timeout_s` set, the supervisor fails a start only after that long without
  progress. Progress is either a `SEMAPHORE_PHASE <name> start|end` line on stdout or a 503 from
  the health path. Progress can stretch the start to at most 2 h. Without the field, the old
  fixed `startup_timeout_s` applies unchanged.
- Phase lines are parsed off the output goroutine and drained on the starting goroutine (no
  data race). Only the standard names (`import`, `weights`, `compile`, `graphs`, `warmup`,
  `cache_miss`) become `engine_<name>` timeline phases. Other well-formed lines still count as
  progress. `appcontrol.StartupCache` and the engine phases are accepted by the directory's
  startup report check and show on the existing start timeline (`app status` JSON,
  `StartTimeline.StartupCache`).

### 4. Measured cold-start estimate

`catalogColdStartSeconds` (`pkg/directory/appdir/catalog_cold_start.go`) uses the nearest-rank
p95 of the revision's fresh starts in the last 30 days (launch intent to first healthy gateway
path), bounded to 60–7200 s and needing at least 3 samples. Starts that restored a startup cache
are left out: the next start may miss, so a run of fast hits never charges a miss below its
cost against the loss cap. Otherwise it falls back to
`CatalogColdStartSeconds`. `RecordCatalogStartRequest` uses it for both the join window and the
charge. The monthly loss count-back still uses the constant.

### 5. Image and disk (ADR-150 item 3)

- Worker recipes (`infra/worker-image-nebius/provision*.sh`, `infra/worker-ami/provision.sh`,
  the stock AL2023 boot path in `ec2prov`): `pigz` installed, `daemon.json` keeps hardening and
  adds `max-concurrent-downloads: 6`, optional `PREPULL_IMAGES` pulled by digest only.
- `infra/validation/engine_prepull.py` derives each GPU profile's pre-pull list from
  `pkg/engines/catalog.json` (built images only, compatible with the driver's CUDA, tags
  refused, at most 4). `infra/worker-ami/prepull-images.json` is generated and `--check` catches
  drift. A Nebius bake plan without `prepull_images` now defaults to the catalog images.
- `pkg/provider/scratch`: a pure scratch-tier planner (local NVMe if it holds the revision,
  otherwise a network disk sized to the need, optionally sized for a fill-time target).
  A startup cache counts only for a revision that declares one, at its limit, three times (the
  fetched archive, the restored copy and a capture's archive). Nebius boot disks grow past
  `disk_gib` only when the profile declares `scratch` or the revision a `startup` block; every
  other start keeps exactly `disk_gib`.
- EC2: profiles that declare `root_volume` or `scratch` get a gp3 root mapping (size from the
  plan, throughput/IOPS, encrypted, delete on termination). Profiles with a declared
  `scratch.local_nvme_gib` mount the instance store at the artifact root at boot. **Opt-in on
  purpose:** a mapped size below the AMI snapshot makes `RunInstances` fail, and
  `Encrypted=true` on an unencrypted snapshot may need KMS permissions. Live CPU profiles
  declare neither and launch unchanged. `aws-gpu-l4.json` and `aws-gpu-a10g.json` declare
  `scratch` and a 1000 MiB/s root. Before a real profile declares storage, check on the AMI it
  launches: the root device name (`/dev/xvda` for AL2023, else set `root_volume.device`, or the
  mapping adds an empty volume), the root snapshot size (the planned `RootGiB`, at least 200 GiB
  for GPU, must not be below it), and the snapshot's encryption (with `Encrypted=true` an
  unencrypted snapshot is copied under the account's default EBS key, which the launcher role
  must be allowed to use; check the KMS permissions in the EBS encryption guide before relying
  on a customer-managed key; not verified here).

### 6. Cache transport (prepared workers)

- **Agent API** (`pkg/appapi/startup_cache.go`), on the long-lived epoch credential (the
  20-minute `aw_` artifact credential would expire before a capture that runs after
  readiness). The directory resolves org and app from the replica the epoch owns, so a worker
  never names either.
  - `startup_cache_lookup`: the record, plus a 15-minute signed versioned grant for the archive
    in the owner's org (own org, or the catalog owner's for a catalog cache).
  - `startup_cache_upload`: starts or resumes the upload, or signs one chunk.
  - `startup_cache_register`: completes the upload, which re-hashes every chunk against the
    manifest, and registers only a completed archive. A worker cannot set the catalog flag.
  - `startup_cache_outcome`: hit, miss or captured on the start timeline.
- An archive is stored as a one-file artifact bundle (`startup-cache.tar.zst`) in the owner
  org's object store, through the same upload, completion and grant path as weights.
  Without an object store (local directories) the actions answer 503 and starts go uncached.
- **Worker side:** `appartifact.FetchObjectFile` downloads whole or multi-part objects in
  parallel (16 streams) and accepts them only at the exact size and SHA-256.
  `PutObjectChunk` uploads 16 MiB chunks through signed grants. `PreparedWorkerClient`
  gains `LookupStartupCache`, `StoreStartupCache` (resumes; skips a completed upload) and
  `RecordStartupCacheOutcome`.
- **Agent loop:** `appdir.StartingReplica(ctx)` gives the replica factory the epoch and
  replica ID. `cmd/sema-app` binds a per-replica source (`withStartupCache`), uses
  `NvidiaSMIGPUFacts`, and keeps the cache under `<artifact root>/startup-cache`, on the same
  disk as the weights: the NVMe instance store when EC2 mounts one there, else the root or boot
  disk the scratch plan sized for it. A replica
  that started on a miss is captured once it has stayed ready for
  `StartupCaptureDelay` (default 60 s, which covers the gateway's first probes), with a
  30-minute capture timeout. Before uploading, the worker asks whether the key is already
  taken, so a second miss of the same key uploads nothing and is not reported as captured.

## Not built (seams)

- Shared hosts (`shared_worker.go`) do not get the cache yet. Only prepared workers do.
- Placement copies (ADR-112): caches are stored and served from the home object store only.
- No eviction: registered archives stay in the org's object store (and count against its
  quota). `startup-cache-purge` removes registry rows only; the archive objects stay until
  removed by hand. Retention only prunes upload chunks.
- `app status` prints the start timeline JSON with `startup_cache`. The console screen has no
  cache column yet.
- Scratch planning estimates the compressed image size (16 GiB for GPU, 2 GiB for CPU) because
  `appdir.CreateRequest` does not carry it; the cache counts at its declared limit.
- Migration 0128 is settled (orchestrator, 2026-12-18): the integration branch tops out at 0127
  and only this branch has 0128; track C2 uses 0129 if it needs one.
- `infra/worker-image-nebius/provision-r7-gpu.sh` belongs to track B. Track C1 keeps its CRIU and
  cuda-checkpoint steps in its own opt-in `provision-snapshot.sh` and adds at most one guarded call
  line here, so the end of this script (pre-pull loop, daemon.json check, preflight, cleanup)
  stays stable.
  Expect a merge to touch both changes.

## Offline verification

- `go test -race` for `pkg/agent`, `pkg/appspec`, `pkg/appcontrol`, `pkg/appartifact`,
  `pkg/appapi` (transport round trip over HTTP: two-chunk upload, completion check, register,
  lookup, parallel fetch; refusals for foreign replica, other epoch, wrong size or digest,
  oversized archive, missing object store), `pkg/provider/...`,
  `pkg/directory/appdir` (with `SEMA_TEST_PG` against local Postgres 17: registry org
  scoping, catalog exception, epoch fence, timeline outcomes, measured p95 charged) and
  `cmd/sema-app` (docs reference regenerated for the new spec fields).
- `SEMA_TEST_DOCKER=1 go test ./pkg/agent -run TestNebiusWorkerImageOnASimulatedHost`
  (simulated Nebius host provisioned with the new `provision.sh`).
- `infra/validation`: `test_worker_recipes.py`, `test_engine_prepull.py`,
  `test_nebius_gpu_bake.py` and the related recipe tests pass, along with
  `engine_prepull.py --check`.

## Unverified (needs the paid check)

- That restore plus a warm compile cache actually shortens a vLLM start on H100, and by how
  much.
- That dockerd 28 uses `unpigz`, and how much 6 parallel downloads help on Nebius and EC2.
- That `pigz` is in the AL2023 repos (the AMI build fails if it is not).
- How large the boot image gets with the pre-pulled engine images (the bake disk stays at 120 GiB).
- Nebius network SSD throughput scaling past 5 units. Instance-store mount logic on a real
  instance.

## Paid-check quote (2026-12-18, not approved, nothing run)

GPUs are priced at the Nebius list rate of $4.50 per H100-hour. Stage is torn down (its
database is kept as snapshot `stage-db-final`), so **check 3 rebuilds stage**
(`semafore_deploy.py infra --env stage`, then `boot --env stage`). The AWS figure is an estimate
from the stage Terraform (4 t3.large services, 2 t3.small, db.t4g.medium single-AZ, one NAT
gateway, two load balancers in eu-north-1), not a past bill.

| Check | What it measures | GPU time | Cost |
|---|---|---|---|
| 1. Nebius bake | R595 H100 image with pigz, 6 parallel downloads and the catalog vLLM images pre-pulled; image size, bake time, whether dockerd uses unpigz | 1 H100, at most 2 h | $9 |
| 2. Disk throughput | Boot-disk read/write at today's size and one larger size; cold engine-image pull with and without the 6-download setting | 1 H100, about 1 h | $4.50 |
| 3. Stage rebuild + readiness | Rebuild stage; on a vLLM catalog revision check progress readiness (phase lines, 503 extends), engine phases on the timeline, split image/app budgets, and GPU facts (compute_cap 9.0, sm_count 132) | 1 H100, about 3 h | $13.50 GPU + about $3.50 AWS (1 h rebuild + 5 h window) |
| 4. Fresh-start series | 8 fresh starts in the same stage window: 1 miss that captures, 5 hits, 2 misses with the cache turned off; then check the catalog estimate switches to the measured p95 | about 3 H100-hours | $13.50 |

- **Total:** about 9 H100-hours, $40.50, plus about $3.50 of AWS for the window: about $44.
- **After the window** stage stays up until the user says to take it down, at an estimated
  $14 per day.
- **Before check 3:** decide whether to restore `stage-db-final` (recommended: keeps
  organizations and the catalog) or start empty. Stage deploys from main through the release
  pipeline, so this branch has to be merged and released first. Checks 1 and 2 do not need stage.
- **Nebius read-only check (2026-12-18 ~20:00 UTC):** CLI signed in; tenant
  `tenant-e00m5gz4brmqv4maec` state ACTIVE (last updated 19:47 UTC today, after the earlier
  suspension); user account ACTIVE; eu-north1 H100 quota 8 with none in use; no instances in the
  project. A read cannot show that a launch will be accepted: if the first instance is refused,
  stop and report.
