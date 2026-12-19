# Track C1 — restoring snapshots without losing user-namespace isolation: options

Status: **decided (user, 2026-12-18: "I like the gVisor option. So lets build it").** Nothing here is measured yet.

**Decision, recorded in ADR-153 and ADR-127 (Amended blocks):**
- **C (gVisor `runsc --nvproxy`) is the target** for customer snapshots, and for customer GPU containers on shared hosts (ADR-131).
- **E (hardened container, no user namespace) is allowed for Semafore catalog engines** with runc + CRIU until C passes its evaluation. F (catalog-only) therefore applies only to the runc path, not to snapshots in general.
- **A (restore into a userns-remapped container) is dropped.**
- What is being built: the option E profile and its checker (`pkg/agent/hardening`), the runsc runtime and checkpoint driver (`pkg/agent/snapshot`, runsc mode of the spike), the opt-in runsc install in `provision-snapshot.sh`, and the customer contract ([`coldstart-c1-customer-snapshot-contract.md`](coldstart-c1-customer-snapshot-contract.md)). The driver pin is in §"Driver pin for nvproxy" below.

The analysis that led to the decision follows unchanged.

It follows the [C1 desk study](coldstart-c1-snapshot-desk-study.md), §7. Every claim about upstream behaviour cites what was read; anything else is marked **unverified**.

## The problem

- ADR-069 slice 2 runs app containers under Docker `userns-remap`, so container root is an unprivileged host user.
- ADR-131 adds: tenants that share a host get a sandboxed runtime (gVisor or Kata). Plain runc is allowed only on hosts dedicated to one org.
- The C1 snapshot path (runc + CRIU + cuda-checkpoint) runs containers **without** a user namespace, so container root is host root. Shipping it as built would undo ADR-069's host protection for every snapshotted app.

Upstream state:
- **NVIDIA Snapshot refuses this case.** A pod with `hostUsers: false` can be checkpointed but not restored. A restore into a pod without its own user namespace fails in CRIU, "which cannot join the restore Pod's network namespace from the source Pod's user namespace" ([limitations.md](https://github.com/ai-dynamo/snapshot/blob/main/docs/overview/limitations.md), read 2026-12-18).
- No other GPU snapshot system documents restore into a user namespace either.

One point frames all the options below:
- A GPU container already exposes the NVIDIA kernel driver's ioctl surface (`/dev/nvidia*`, `/dev/nvidia-uvm`), with or without a user namespace.
- `userns-remap` protects against misuse of root inside the container: files, capabilities and namespace tricks. It does not protect against a driver bug.
- Only a sandbox that proxies the driver interface (gVisor nvproxy filters ioctls) or a VM boundary reduces that surface.

## Options

### A. Restore into a userns-remapped container

**What it needs.**
- CRIU dumps and restores user namespaces it creates itself. A runc restore lets CRIU create every namespace fresh, using the uid/gid maps recorded in the image.
- The failure NVIDIA hit comes from joining **pre-created** namespaces: their placeholder pod's netns, owned by another user namespace.
- We would hit the same failure if Docker or the agent pre-created the network namespace. So we would have to let CRIU create the netns inside the new user namespace and plumb a veth into it after restore.
- cuda-checkpoint and the CRIU CUDA plugin run as host root against host PIDs. Device nodes are mode 0666, so a user namespace should not block them. **Unverified.**

**Upstream status.**
- No published GPU restore inside a user namespace was found.
- Whether runc's checkpoint tests cover user namespaces with the CUDA plugin: **unverified**.

| Isolation strength | Effort | Risk |
|---|---|---|
| Same as today (ADR-069 kept) | High: 2–4 weeks, mostly unknowns (netns plumbing, CRIU userns plus plugin interplay, Docker's subuid mapping reproduced outside Docker) | High: no prior art; the most experienced team (NVIDIA) declined it |

### B. Dedicated-org hosts, no user namespace, other isolation

- Snapshots run only on hosts whose every allocation belongs to one org. ADR-131 already allows plain runc there.
- The cross-org boundary is the VM.
- An escape from one container reaches only that org's other replicas and our agent, including the worker's launch credential and mTLS identity.
- Mitigations: option E's hardening, plus a narrowly scoped worker credential.

| Isolation strength | Effort | Risk |
|---|---|---|
| Strong between orgs (VM); medium container-to-host | Low–medium: placement must keep snapshot hosts single-org (C2 placement is keyed per org already) | Medium: a warm pool per org costs much more than a shared pool. Snapshot restore would effectively be a dedicated-customer feature |

### C. gVisor (runsc) with nvproxy

- gVisor has its own checkpoint/restore and does not use CRIU.
- nvproxy has `save_restore.go`, with device remapping across save/restore since 2026-06-25, and it is actively maintained (last change 2026-10-06; [repo](https://github.com/google/gvisor/tree/master/pkg/sentry/devices/nvproxy)).
- Modal runs exactly this combination in production: the CUDA checkpoint driver API, then gVisor's checkpoint ([Modal, 2025-07-30](https://modal.com/blog/gpu-mem-snapshots)).
- ADR-131 already names gVisor for customer containers on shared hosts. This option makes snapshots and cross-org sharing one runtime decision instead of two.

Costs:
- **Driver support:** nvproxy supports an explicit list of driver versions, and our pinned **595.112.13 is not listed**. Decided 2026-12-18: keep 595.112.13 and force the 595.112.07 ABI. See "Driver pin for nvproxy" below.
- **Compatibility:** nvproxy's ioctl allowlist may reject what some engines need.
- **Overhead:** syscall overhead on the CPU side, measured per engine.
- **Restore:** gVisor's own restore restores the sandbox, not one process tree, so the store format changes.

| Isolation strength | Effort | Risk |
|---|---|---|
| Strongest practical option: userspace kernel plus ioctl filtering of the driver | High: a new runtime for GPU containers, not only snapshots; 3–6 weeks, plus a paid compatibility and overhead check per engine | Medium–high: driver pin coupling and engine compatibility, but it has production prior art (Modal) |

### D. Kata Containers (micro-VM)

- The GPU is passed through to the guest with VFIO.
- Snapshotting a VM that holds a passed-through GPU needs device-state migration. On NVIDIA data-centre GPUs that is a vGPU feature, not plain passthrough.
- No upstream Kata GPU snapshot support was found (**unverified** that none exists).

| Isolation strength | Effort | Risk |
|---|---|---|
| Strongest (hardware VM boundary) | Very high | Snapshots probably impossible without vGPU licensing. **Not viable for snapshot restore.** It stays a candidate for ADR-131 isolation without snapshots |

### E. No user namespace, but a hardened container

The container gets the following on top of ADR-069's always-applied set. The spike bundle is the starting point; the hardening is not in the harness yet.
- a **non-root numeric UID** (ADR-069 strict mode: `65532:65532`), so container "root" is not host root;
- every capability dropped;
- a seccomp profile that also blocks io_uring (NVIDIA Snapshot requires that) and other syscalls the engine does not use;
- the AppArmor `docker-default`-style profile;
- a read-only root with writable scratch and cache mounts. The writable-layer diff then comes from those mounts instead of an overlay upper directory.

Notes:
- CRIU restores the process credentials, so a non-root process restores as non-root.
- Catalog images that run as root need their cache directories owned by the chosen UID.

| Isolation strength | Effort | Risk |
|---|---|---|
| Medium: close to userns-remap for a non-root, capability-less process. It loses userns's protection only for a process that regains root (setuid, exploits), which `no-new-privileges` and no capabilities already block. The driver surface is unchanged in every non-sandbox option | Low–medium: about 1 week inside C2, plus checking that each engine runs non-root | Medium: kernel and driver bugs remain the residual risk, as they do today |

### F. Snapshots only for Semafore's own catalog engines

- Restore is offered only for exact catalog image digests: images we build and review (semafore-engines).
- Customer containers keep today's start: Docker with userns-remap, the startup cache (track B) and the warm host pool.
- The snapshot holds no customer code and no customer data, because it is taken before any session.
- The remaining threat is a catalog engine compromised by malicious input, for example remote code execution through a request. Option E's hardening covers that.

| Isolation strength | Effort | Risk |
|---|---|---|
| Medium–strong when combined with E (trusted code, hardened runtime) | Low: a policy check at placement (catalog digest list) | Low for the platform. The product limit: dedicated customer apps get caches and warm hosts, not snapshots, until C or A lands |

## Recommendation

1. **Now (C2): F + E.**
   - Snapshot restore only for catalog engine digests.
   - Restored containers run non-root, with no capabilities, seccomp that blocks io_uring, AppArmor and a read-only root.
   - Placement may share these hosts across orgs, because the code inside is ours. ADR-131's sandbox rule is about customer containers.
   - This serves ADR-153's main targets (catalog TTS, vision and Omni, sold per use) without weakening ADR-069 for customer code.
2. **Next: evaluate C (gVisor nvproxy)** as the single runtime for customer containers on shared hosts, which ADR-131 already requires. If it passes, it also gives customer containers snapshots.
   - Run it as a time-boxed paid check, alongside or after the C1 spike.
   - Driver: 595.112.13 on the forced 595.112.07 ABI (decided 2026-12-18, see below).
3. **Drop A for now.** High effort, no prior art, and NVIDIA declined it. Revisit only if C fails and customers need snapshots on dedicated hosts; there, B already gives VM-level isolation between orgs.

## Decisions for the user (answered 2026-12-18)

Answered: the user chose C as the target for customer snapshots, with E kept for catalog engines on runc until C is proven. The questions as they were put:

1. **Accept F + E for C2?** Snapshots only for Semafore catalog engines, in hardened containers without a user namespace. The trade-off: a restored catalog container's isolation from the host rests on a non-root UID, no capabilities, seccomp and AppArmor, not on userns-remap.
2. **Fund a gVisor nvproxy evaluation?** It is the path to snapshots for customer containers and to cross-org shared hosts (ADR-131). It is a paid check with its own approval, and it may require moving the fleet driver pin to an nvproxy-listed R595 build.

## Driver pin for nvproxy (desk check, 2026-12-18)

Read-only, from gVisor's source and docs at its latest release, **`release-20261214.0`** (GitHub release published 2026-12-16), and master. The repository now lives at `github.com/gvisor/gvisor`.

**What nvproxy supports** (`pkg/sentry/devices/nvproxy/version.go`):
- **R595:** only **595.112.07** is supported. 595.44.02 and 595.71.05 are registered as *unsupported*. 595.91.07 is left out on purpose, quoting the source, "because it has unfixed security issues". A comment mentions 595.104.02, but it is not registered.
- **595.112.13 (our ADR-148 pin) is not in the table at all.** gVisor treats it as unknown.
- **R590:** 590.48.01. **R580:** thirteen builds, from 580.65.06 to 580.196.11, which includes our recorded R580 fallback 580.196.11. Newer branches 610, 615 and 620 are also listed.
- Master adds one control command and no driver versions. `runsc nvproxy list-supported-drivers` prints the supported list.

**Flags:**
- `--nvproxy-allow-unsupported-driver` (added 2026-06-12) only works for versions registered as unsupported. The GPU docs say unknown versions "will always fail to start", so it does not help with 595.112.13.
- `--nvproxy-driver-version=<x.y.z>` forces a listed ABI on any host driver. The docs call this "not officially supported".

**Checkpoint and restore with GPUs:**
- `runsc checkpoint --cuda-checkpoint-path <path in container>` makes gVisor find every CUDA process and run cuda-checkpoint on them inside the sandbox before saving.
- `runsc restore` needs no GPU flag and toggles the processes back.
- Restore remaps GPUs by position. It needs the same GPU model and at least as many GPUs, and it reuses the driver ABI saved in the image.
- Restore refuses rootless mode.
- A third-party issue (gvisor/gvisor#16724, 2026-10-30) reports single-GPU restore with a p50 of 0.314 s on H100 with driver 610.57.04. Not reproduced by us.
- **Correction to option C above:** gVisor's docs and blog do not mention Modal. The Modal claim rests on Modal's own blog post only.

**Decision (user, 2026-12-18: "Keep .13"; this supersedes "Use 595.112.07" from earlier the same day).**
1. **The fleet keeps 595.112.13 (ADR-148 unchanged).** 595.112.07 was rejected after the security check:
   - NVIDIA bulletin 5950 (2026-12-07, updated 2026-12-09) lists CVE-2026-65152 (CVSS 8.8, kernel-mode driver, local unprivileged attacker with GPU device access).
   - It names every R595 Linux version before 595.112.13 as affected.
   - The packages check passed: `nvidia-fabricmanager`, `libnvidia-nscq` and `nvidia-imex` exist at both builds in NVIDIA's ubuntu2404 repository.
2. **runsc runs with `--nvproxy-driver-version=595.112.07` on 595.112.13, by default.**
   - Evidence: the open-gpu-kernel-modules diff 595.112.07...595.112.13 is one commit, and none of its 17 files is under `src/common/sdk/nvidia/inc` or a UVM ioctl header. The changes are permission checks for read-only memory.
   - `snapshot.NvproxyPolicy` holds the rule: 595.112.13 is forced to 595.112.07, 595.112.07 runs natively, and any other driver is refused with `nvproxy_driver_unapproved` unless an operator override is set.
   - The spike (`--nvproxy-driver-override`), the agent (`SEMAFORE_NVPROXY_DRIVER_OVERRIDE`, plus a check of the runsc arguments in `daemon.json`) and `provision-snapshot.sh` (`RUNSC_NVPROXY_DRIVER_OVERRIDE`) apply it. The manifest records `nvproxy_forced` and `nvproxy_override`.
3. **Upstream:** registering 595.112.13 on the 595.112.07 ABI is drafted for the user to submit, in [`coldstart-c1-gvisor-nvproxy-595-112-13-registration.md`](coldstart-c1-gvisor-nvproxy-595-112-13-registration.md). Once it is in a gVisor release, the forced ABI goes away.
4. **Paid evaluation:** runsc with the forced ABI must pass the ADR-127 protocol on 595.112.13 (desk study §8a).

**Docker integration notes for C2:**
- `runsc install --runtime=runsc -- --nvproxy=true ...` registers the runtime in `daemon.json`.
- GPUs come from `--gpus` or CDI.
- `--nvproxy` and `--nvproxy-docker` are now marked legacy: GPU support turns on when NVIDIA devices are in the spec.
- Only the `compute,utility` driver capabilities are allowed by default.
- Our Docker daemon runs with `userns-remap`. Whether runsc accepts a userns-remapped container spec is **unverified**. gVisor sandboxes itself, so the customer runsc containers may need `--userns=host`. This is item 1 of the paid evaluation.

