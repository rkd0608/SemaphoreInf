# Track C1 — GPU snapshot go/no-go: desk study and spike harness

Status: **phase 1 done (desk study, harness, reviewed bake step); phase 2 (paid 1×H100 spike)
waits for approval.** Date: 2026-12-18. Decisions this serves: [ADR-127](../adr/0127-gpu-snapshot-restore.md)
and [ADR-153](../adr/0153-modal-level-cold-start.md) track C1.

Nothing here was run on a GPU. Every number below comes from published sources, not from our own
measurement. The harness passes its unit and fake-runtime tests only.

Sources were read on 2026-12-18 through `gh api` and web scrapes. Where a fact could not be
confirmed, it is marked **unverified**.

## 1. Versions and requirements

| Component | Version to use | Why, and what it requires |
|---|---|---|
| NVIDIA driver | **R595** (595.112.13, ADR-148; kept 2026-12-18 for the CVE-2026-65152 fix, with gVisor on the forced 595.112.07 ABI). R575 is ruled out. | NVIDIA Snapshot requires kernel driver **≥ 580** ([prerequisites](https://github.com/ai-dynamo/snapshot/blob/main/docs/get-started/prerequisites.md)).<br>CRIU 4.3's CUDA plugin uses the driver-API backend on r580+ and falls back to the `cuda-checkpoint` CLI on r565/r570.<br>580 adds GPU migration: restore onto another device of the same chip with `--device-map`.<br>Our serving image (575.57.08) can only use the slower CLI path, with no migration.<br>**The spike therefore needs the R595 image, or R595 installed on the spike VM.** |
| Driver match on restore | Exact build | NVIDIA Snapshot refuses a restore across driver builds (`mustMatch` in [api/compat/checks.go](https://github.com/ai-dynamo/snapshot/blob/main/api/compat/checks.go); its code comment cites a failure between 560.35.03 and 560.35.05).<br>NVIDIA itself publishes no rule.<br>`snapshot.Manifest.Compatible` already requires exact driver, CUDA, CRIU and cuda-checkpoint versions. |
| CRIU | **4.3.1** (2026-11-12), built from source with `cuda_plugin` | 4.3 is the first release with NVIDIA's restore speed-ups:<br>– native AIO for private-VMA restore (#3022)<br>– parallel memfd restore through `asyncd` (#3021)<br>– `--image-io-mode direct` (O_DIRECT, #3066)<br>The CUDA plugin first shipped in 4.0 (2024-09).<br>4.3 reworked the plugin: driver-API backend, plus `cuda_plugin.device-map=`, `.backend=` and `.timeout=` options.<br>The PPA build (`4.3-1ppa2.24.04` for noble) is **not confirmed** to ship `cuda_plugin.so`, so the bake builds from the pinned source.<br>Ubuntu 24.04 has no `criu` package in the archive.<br>The external-memory provider (#3119) is merged to `criu-dev` only and is not in a release. |
| cuda-checkpoint | NVIDIA binary (no tags; last commit "615 Features", 2026-11-20) | Only GPU mode `manual` needs it.<br>Distributed as a binary under the NVIDIA SDK EULA, so **licence review is needed** before baking it into an image.<br>Actions: `lock`, `checkpoint`, `restore`, `unlock`, `--get-state`, `--toggle`, `--get-restore-tid`.<br>Not supported: UVM, IPC created with `cuMemExportToShareableHandle`, MIG, MPS.<br>No rollback on error.<br>On 610+, legacy `cuIpcGetMemHandle` IPC works through job files. |
| runc | Docker 28.3.0's bundled runc; newest is 1.6.1 | Needs `checkpoint`/`restore` with `--image-path`, `--work-path`, `--file-locks` and `--bundle --detach`, all long-standing.<br>A minimum version was not confirmed; the bake prints `runc --version`.<br>A separate runc pin is optional. |
| containerd | Not used by the spike | Its v2.4 Go client has `Checkpoint`/`Restore`, but pulling containerd/v2 into `go.mod` buys nothing over driving runc for the spike.<br>NVIDIA Snapshot's restore proxy needs containerd ≥ 2.2 with NRI ≥ 0.10. That matters only for Kubernetes. |
| Kernel / cgroups | ≥ 5.13, cgroup v2 | NVIDIA Snapshot's documented floor. Ubuntu 24.04 (6.8) meets both. |
| Docker checkpoint | Not used | Still marked Experimental in current Docker docs. ADR-127 decision 5 stands. |

## 2. How NVIDIA Snapshot drives vLLM and SGLang

Repository facts for [ai-dynamo/snapshot](https://github.com/ai-dynamo/snapshot):
- Apache-2.0 licence, written in Go.
- Latest release v0.3.2, 2026-12-08. Not yet recommended for production.

**Orchestration.**
- A Helm release installs an operator and a privileged agent DaemonSet (`hostPID`, `hostIPC`, `hostNetwork`).
- The agent drives CRIU and the CUDA checkpoint API inside the container's namespaces. It does **not** call `runc checkpoint`.
- Checkpoint order: GPU state, then CRIU dump (which always kills the source), then the overlay rootfs diff.
- Restore order: CRIU restore, CUDA restore (PID remap, restore, unlock), then wake.
- CRDs: `PodSnapshot`, `SnapshotJob`, `PodGroupSnapshot`/`Restore`. A restore is triggered by the `nvidia.com/restore-from` annotation.

**Workload contract** ([workload-contract.md](https://github.com/ai-dynamo/snapshot/blob/main/docs/reference/workload-contract.md)).

Sentinel files in `$SNAPSHOT_CONTROL_DIR`:
- the workload writes `ready-for-snapshot` once quiesced; the readiness probe gates on it;
- the agent writes `restore-complete`;
- `refresh-environment` passes new environment values;
- the workload writes `<framework>-restore-ready` once serving.

Or, instead of sentinel files, a `checkpointReadinessProbe` plus a `postRestore` hook (file or HTTP).

**vLLM** ([app.py](https://github.com/ai-dynamo/snapshot/blob/main/docs/using-snapshot/vllm/app.py)):
- Before the checkpoint: `pause_generation()`, then `release_kv_cache_memory()`; needs `enable_sleep_mode=True`.
- After restore: `wake_up()`, `resume_generation()`, `check_health()`.
- **Weights stay on the GPU.** cuda-checkpoint copies them to host memory during the dump.

**SGLang:**
- Before the checkpoint: `pause_generation(mode="retract")`, then `release_memory_occupation(tags=["kv_cache"])`; needs `enable_memory_saver=True` and `enable_weights_cpu_backup=False`.
- After restore: `resume_memory_occupation(tags=["kv_cache"])`, then `continue_generation()`.

**KV cache (VMM unmap).**
- The KV cache is allocated through `cuMemCreate`/`cuMemMap`.
- It is freed with `cuMemUnmap` and `cuMemRelease`, but **not** `cuMemAddressFree`. The virtual address therefore stays reserved for the captured CUDA graphs.
- Qwen3-0.6B's checkpoint shrank from ~190 GiB to ~6 GiB.

**GPU Memory Service (GMS)** lives in Dynamo `lib/gpu_memory_service`, not in snapshot.
- It is an out-of-process VMM owner, one per GPU, that hands out memory file descriptors over a Unix socket (`--load-format gms`).
- It takes weights out of the CRIU image: gpt-oss-120b drops from 129 GiB to 6.7 GiB, plus a 74 GiB weight artifact.
- In May 2026 it was gated on a pending driver patch. Whether it ships in v0.3.x is **unverified**; v0.3 uses PageBroker "GPU CustomStorage" instead, which needs user-mode libcuda ≥ 615 (CUDA 13.4).
- We need neither GMS nor PageBroker for a single-GPU spike.

**Environment it sets:**
- `VLLM_WORKER_MULTIPROC_METHOD=spawn` and `HF_HUB_OFFLINE=1`; the harness sets both.
- For NCCL engines: `NCCL_IB_DISABLE=1` and `TORCH_NCCL_ENABLE_MONITORING=0`.

**What the harness uses first.** vLLM's built-in sleep mode over HTTP (`VLLM_SERVER_DEV_MODE=1`, `/sleep?level=1`, `/wake_up`, `/is_sleeping`), as Modal does:
- Level 1 offloads the weights to host memory inside vLLM and discards the KV cache. CRIU then dumps the weights as ordinary pages, and cuda-checkpoint has almost nothing left to copy.
- The bytes moved are about the same as NVIDIA's keep-on-GPU route. Only the copier differs: torch on `wake_up` versus the driver on CUDA restore.
- Level 2 drops the weights, so a restore would reload them. The hook refuses it.
- `snapshot.HTTPHook` is ready for track A's pause/resume handshake, and NVIDIA's keep-on-GPU contract can be added as a third hook once track A publishes it.
- Track A's note (`coldstart-track-a.md`) had not appeared when this was written.

## 3. Multi-process and multi-GPU limits

**Multi-process (one GPU).**
- vLLM V1 runs an API server plus an EngineCore process. Both are restored by CRIU as one process tree.
- In plugin mode, CRIU's CUDA plugin finds every CUDA task in the tree.
- In manual mode the harness:
  - lists CUDA processes through `nvidia-smi --query-compute-apps`, intersected with `runc ps`;
  - records their **namespace** PIDs in the manifest;
  - after restore, maps them back to the new host PIDs. CRIU keeps namespace PIDs but host PIDs change, and a checkpointed process holds no GPU context, so nvidia-smi cannot list it.
- The protocol fails `multi_process` when a restore has fewer CUDA processes than the reference. It also notes when the workload ran only one CUDA process, because then the criterion is not exercised.

**Multi-GPU (one node).**
- NVIDIA Snapshot supports it from v0.3 with `cuinterpose-launch` and libcuda ≥ 615.
- Restore needs the same GPU model and count, and, per CRIUgpu, the same device order.
- NCCL, RDMA and established TCP state cannot be checkpointed, so multi-node is out.
- Qwen3-Omni on 2 GPUs comes after the single-GPU case passes (ADR-153), and probably needs the 615 user-mode driver. **Open question for C2.**

## 4. Storage

- Restore is bound by storage. NVIDIA's CRIU numbers:
  - Qwen3-8B (26 GiB): 24 s upstream, 11 s with AIO, 4.7 s with AIO plus parallel memfd;
  - gpt-oss-120b (129 GiB): 119 s, then 54 s, then 15 s.
- AIO keeps 128 reads in flight with O_DIRECT. NFS without O_DIRECT falls back to buffered reads.
- Published restores (B200, VAST NFS): 3.59–42.69 s, against cold starts of 87–1,111 s.
- **What this means for us:**
  - Nebius H100 VMs have network disks that scale per 93 GiB unit to about 2 GiB/s (ADR-153). A 26 GiB snapshot needs at least ~13 s just to read at that rate.
  - The spike therefore measures both a disk restore (page cache dropped) and a warm-host restore (snapshot in page cache, `--no-drop-caches`). The warm-host case is the realistic C2 pool case: an H100 VM has ~200 GiB of RAM.
  - A ≤ 15 s p95 for an 8B model is plausible only warm or on local NVMe. A 0.5–0.6B model should pass either way.
- The store keeps snapshots as plain files with a manifest of SHA-256 digests. The restore path checks sizes only; hashing is left to the artifact download path (ADR-153).

## 5. Reuse NVIDIA Snapshot's agent, or write our own path?

**Write our own runc path now. Port selected NVIDIA pieces later if the spike needs them.**

- The licence (Apache-2.0) allows reuse with attribution.
- The structure does not fit us:
  - every flow is Kubernetes objects;
  - `snapshotctl` needs the operator and agent;
  - the agent links containerd/v2, NRI and cri-api.
- Our workers run Docker on VMs with no kubelet (ADR-127 decision 5).
- What is worth taking, unverified outside Kubernetes:
  - `cuda-checkpoint-helper` (C, calls libcuda directly, adds `--device-map`);
  - the `api/compat` checks (driver, GPU model and count, kernel, CPU features);
  - the `snapshot_inet_remap.so` CRIU plugin;
  - the `nsrestore` device-mount preparation.
- runc issue [#4522](https://github.com/opencontainers/runc/issues/4522) is open: checkpointing a container that uses the nvidia-container-runtime hook fails on bind-mounted `/proc/driver/nvidia/gpus/...` with "unreachable sharing".
  - NVIDIA avoids it by preparing GPU mounts itself.
  - Our bundle does the same: it applies the worker's CDI edits (`/etc/cdi/nvidia.yaml`) directly into the OCI spec, with no legacy hook. It is the same spec for the checkpointed container and every restore.

## 6. The harness (built, tested locally)

The harness lives in `pkg/agent/snapshot/`. It is new code, and nothing in the agent calls it.

Every entry point refuses unless `SEMAFORE_SNAPSHOT_SPIKE=1` is set (or `Options.Enabled`); a fallback then records the reason code `disabled`.

**Package files:**
- `manifest.go`
  - snapshot key: org, app, revision, image digest, revision config digest, secret version, driver, CUDA, GPU count, and per GPU the name, compute capability and SM count; device UUIDs are not part of it;
  - `Compatible` returns stable reason codes; unknown facts never match.
- `store.go`: staging directory, then an atomic rename into `<root>/<key>/`. The manifest lists each file's size and SHA-256. Path escapes and non-regular files are refused.
- `runtime.go`
  - `runc` argv for run, checkpoint, restore, ps, exec and delete, on a state root separate from Docker's;
  - `cuda-checkpoint` per-PID actions;
  - CRIU config: `tcp-close`, `ghost-limit`, and in manual mode `libdir` pointed at an empty directory so the plugin stays out.
- `hooks.go`: `VLLMSleep` (level 1 only, confirmed through `/is_sleeping`, no keep-alive because CRIU refuses established TCP), `HTTPHook` and `NoHook`.
- `control.go` (2026-12-18, track A §3a): each replica gets its own engine control token (`NewControlToken`: 32 bytes from crypto/rand, base64url). It reaches the container only as `SEMAPHORE_CONTROL_TOKEN` in a fresh start's environment, and both hooks send it as `Authorization: Bearer`. `ControlToken` prints and marshals as `[redacted]`.
  - The snapshotted process's token is kept beside the snapshot in `control-token` (mode 0600). It is left out of the manifest, which records only `control_auth`. The CRIU image already holds the token in memory.
  - A restore needs a different new token and the container's control directory, or it falls back with `control_token_unavailable`.
  - On restore, the snapshotter writes `refresh-environment` (owned by the directory's owner, mode 0600) and authorises `/snapshot/resume` with the old token. The engine switches tokens before it wakes. The snapshotter then removes the file and, when the hook has a `CheckURL` (track A: `GET /snapshot`), confirms that the new token works.
- `bundle.go`: `BuildSpec` fills `runc spec`, applies CDI device nodes, mounts and hooks, and passes the CRIU config through the `org.criu.config` annotation. `OverlayLayer` mounts a per-container overlay over the unpacked image; the upper directory's tar is the writable-layer diff a restore starts from.
- `snapshotter.go`
  - `Checkpoint` runs: pause, then (manual mode) lock and checkpoint every CUDA process, then CRIU dump, then rootfs diff, then commit. It undoes everything on failure.
  - `Restore` runs: facts, then key, then manifest, then `Compatible`, then size check, then bundle, then CRIU restore, then (manual mode) CUDA restore and unlock, then resume. It deletes a partial container. Each step is timed.
  - `StartOrRestore` falls back to the normal start and records `start_mode=restore|fresh|failed` with the reason.
- `facts.go` and `procs.go`: nvidia-smi facts (adds `compute_cap`); the SM count comes from a CUDA probe, because nvidia-smi does not report it. Also the NSpid mapping.

**Spike runner** (`pkg/agent/snapshot/spike/`, `cmd/sema-snapshot-spike`). It runs the ADR-127 protocol on one host:
1. One fresh reference start, which gives the cold-start time and the reference outputs under fixed seeds (one greedy prompt and one sampled prompt with a seed).
2. A second fresh start that serves nothing, which is checkpointed.
3. Then the read rate.
4. Then N restores into fresh containers. Each restore is timed to the same `/health` probe a normal start passes, and is checked for:
   - identical outputs;
   - no file marker left by any earlier instance;
   - the same number of CUDA processes;
   - GPU memory released after stop.

The page cache is dropped before each restore unless `--no-drop-caches` is passed.

Verdict rules:
- **GO** requires all of the following:
  - N ≥ 30 and every restore succeeded;
  - every output matched and isolation was clean;
  - every restore had all its processes and released the GPU;
  - p95 ≤ 15 s.
- A p50 above 10 s is recorded as a note, as ADR-127 asks.
- Fewer than 30 restores gives **INCOMPLETE**.

Tests (`go test -race ./pkg/agent/snapshot/... ./cmd/sema-snapshot-spike/`): pass, with 84% coverage of `snapshot` and 78% of `spike`. `golangci-lint` v2.15 could not type-check against the local Go 1.27 standard library, which is a tooling mismatch; `go vet` is clean.

**Known gaps the paid spike must answer:**
- whether runc re-runs the CDI `createContainer` hooks on restore;
- whether vLLM holds any TCP socket at checkpoint time, such as a ZMQ socket over TCP; `tcp-close` in the CRIU config covers sockets closed at restore, but `runc checkpoint` without `--tcp-established` refuses established ones;
- whether the exact make targets for building CRIU are right;
- the SM-count probe needs torch in the image; `--sm-count` overrides it;
- host network only, as below.

## 7. Safety gaps before any customer use (C2, not the spike)

- **Encryption.** The spike store is plaintext. ADR-127 requires per-org, per-revision encryption (ADR-119). The spike must run only Semafore catalog images with no customer secrets.
- **User namespaces.**
  - Our Docker runs app containers with `userns-remap` (ADR-069).
  - The spike's runc containers have no user namespace, so the container's root is host root.
  - NVIDIA Snapshot cannot restore `hostUsers:false` pods either.
  - C2 must either prove a CRIU restore inside a user namespace or accept an isolation trade-off. **This needs a decision; it is a real isolation regression.**
- **Networking.** The spike uses the host network namespace, so the engine port is the host port. Production needs a private network namespace per container. That is standard for CRIU through runc's external netns, but it is not exercised here.
- **io_uring.** NVIDIA's limitations page requires the seccomp profile to block io_uring.

## 8. Phase 2 plan (paid; sent to the orchestrating session for approval)

**Host choice: a Nebius 1×H100 VM, not RunPod.**
- RunPod Pods are containers on RunPod's Docker, which the docs describe as "Runpod runs Docker for you". There is no Docker of our own, no privileged mode, and the driver is RunPod's host driver. CRIU and cuda-checkpoint need root on the host, `CAP_SYS_ADMIN` or `CAP_CHECKPOINT_RESTORE`, and driver ≥ 580.
- A Nebius VM is a whole VM with root, and we choose the driver.

**Plan:** time-box 10 h; cap ≈ $60 at Nebius's $4.50/GPU-hour list price, plus disk.

**Quote (re-quoted 2026-12-18 at the $4.50/GPU-h list rate):**
- GPU: 1 H100 × 10 h × $4.50 = **$45**.
- The other ≈ $15 of the $60 cap covers the 5×93 GiB network SSD, boot and driver install time, and slack. If Nebius bills that disk separately above that amount, the cap holds by cutting GPU hours, not by spending more.
- If the VM is kept up after the run (see Teardown), it costs $4.50 per hour, ≈ $108 per day, until the user says to tear it down.
- **No stage dependency.** Stage is torn down, and the spike does not need it: the VM runs `sema-snapshot-spike` by itself, with no controller, directory, gateway or database. Nothing on stage has to be stood up for it.
1. Boot `ubuntu24.04-driverless` with a 5×93 GiB network SSD.
2. Install the R595 driver, Docker and the toolkit with `provision-r7-gpu.sh` on the VM itself, with no image bake.
3. Pin and install CRIU 4.3.1 with `provision-snapshot.sh`. Pinning means one approved download of each artifact.
4. Run vLLM with Qwen3-0.6B:
   - 30 restores in plugin mode with the page cache dropped;
   - then 10 warm restores;
   - then Qwen3-8B the same way;
   - manual mode only if plugin mode fails.
5. Run Qwen3-TTS once track A's hooks land. Otherwise run it with `NoHook` and record the result as informational.

**Exit criteria:**
- The ADR-127 set: 30/30 restores, identical outputs, clean isolation, every process restored, GPU released, and p95 ≤ 15 s on the GPU, measured for both disk and warm restores.
- If it fails: record why, and stop C2's snapshot part (ADR-153).

**Teardown:** the VM stays up until the user says to tear it down, per standing instruction.

### 8a. gVisor evaluation on the same VM (re-quoted 2026-12-18, ADR-153 Amended)

The user chose gVisor for customer snapshots (2026-12-18), so the paid evaluation now covers both runtimes. They run **on the same VM, back to back**: the runc run above first, then a runsc run with the same models and the same protocol (`sema-snapshot-spike --runtime runsc`, hardened profile on).

**Driver for the VM: 595.112.13, the fleet pin** (user, 2026-12-18: "Keep .13"; 595.112.07 is affected by CVE-2026-65152, NVIDIA bulletin 5950).
- Both runs use it, so the comparison is not skewed by a driver change. CRIU's CUDA plugin needs ≥ 580.
- nvproxy at gVisor `release-20261214.0` lists only 595.112.07 in the R595 branch, so the runsc run uses `--nvproxy-driver-version=595.112.07`. That is the default for this driver in the spike, the agent and `provision-snapshot.sh`.
- The driver `.run` is already pinned (`artifacts-r595.json`). The gVisor tarball needs one approved download pin, besides the CRIU pins.

**runsc run, after the runc run:**
1. `WORKER_SNAPSHOT_RUNSC=1 provision-snapshot.sh`: install runsc, register the Docker runtime, check AppArmor.
2. **Docker integration check, ≈ 0.5 h.** `docker run --runtime runsc --gpus 1` under the worker's `userns-remap` daemon, plus `nvidia-smi` and a vLLM health check, records whether runsc needs `--userns=host`. The spike itself drives runsc directly, so this is the one step that exercises the ADR-131 path.
3. **Per-engine overhead, fresh starts on both runtimes, 3 starts each:**
   - container create to ready;
   - prompt time (`reference_generate_s`);
   - GPU memory after load.
   - Measured for Qwen3-0.6B, Qwen3-8B and Qwen3-TTS (TTS informational without track A's hooks).
4. **Restore protocol under runsc:**
   - Qwen3-0.6B, then Qwen3-8B: 30 restores with the page cache dropped, then 10 warm restores.
   - The ADR-127 criteria plus `hardened_profile`. Compared with the runc numbers: p50 and p95 restore, image size, `generate_s` after restore.
5. Known gVisor limits to watch:
   - CUDA IPC handles and multicast (gvisor/gvisor#16723);
   - `cudaMallocManaged` under KVM (we use systrap);
   - multi-GPU is out of scope on a 1-GPU VM.

**Quote at $4.50/GPU-h list:**

| Part | GPU hours | GPU cost |
|---|---|---|
| runc run (§8 above) | 10 | $45.00 |
| runsc install and Docker check | 1 | $4.50 |
| Per-engine overhead, both runtimes | 2 | $9.00 |
| runsc restore protocol, 0.6B and 8B | 5 | $22.50 |
| **Total, one VM** | **18** | **$81.00** |

- Cap: **≈ $100**, which covers the 5×93 GiB network SSD over the longer run, boot and driver time, and slack. As before, the cap holds by cutting GPU hours: the runsc restore protocol shrinks to 0.6B only, not more spend.
- Kept up afterwards, the VM still costs $4.50/h (≈ $108/day) until the user says to tear it down.
- No stage dependency.

**Exit criteria for gVisor:**
- **runsc with the forced ABI passes the ADR-127 protocol on 595.112.13.** The host runs the fleet driver, runsc uses `--nvproxy-driver-version=595.112.07`, and the manifests record `nvproxy_forced: true`. The pass covers 30/30 restores, identical outputs, clean isolation, every process restored, the GPU released, p95 ≤ 15 s, and the hardened check. A pass is also the hardware evidence the upstream registration draft cites (`coldstart-c1-gvisor-nvproxy-595-112-13-registration.md`).
- If runsc fails in a way that points at the forced ABI (nvproxy errors on an ioctl or control), stop. Record the call, and run `tools/nvidia_driver_differ` before anything else.
- Per-engine overhead recorded: steady-state prompt time within 10% of runc, as a target rather than a gate. The user decides on a worse number.
- If runsc fails while runc passes: catalog engines go ahead on runc + option E (ADR-153 Amended), and customer snapshots wait. The failure reason and the gVisor issue are recorded.
