# Customer GPU snapshots under gVisor: the opt-in contract

Status: **design note, 2026-12-18.** This follows the user's decision ("I like the gVisor option. So lets build it"), recorded in ADR-153 and ADR-127.
- **Built:** only the spec validation, behind `SEMAFORE_SNAPSHOT_SPEC=1` ([`pkg/appspec/startup_snapshot.go`](../../pkg/appspec/startup_snapshot.go)).
- **Not built:** nothing customers run yet. The runtime pieces are in the [options doc](coldstart-c1-userns-restore-options.md).
- **Not measured:** nothing. The gVisor path has its own paid evaluation (§7).

## 1. What a customer gets

A revision that opts in starts as follows:
1. The platform takes **one snapshot per revision, GPU type, driver and runtime**, after the first start passes health and before any session.
2. Every later replica of that revision on a matching host is **restored from it**, instead of starting the engine.
3. The restore runs under **gVisor (`runsc` with nvproxy)**, which ADR-131 already requires for customer containers on shared hosts. A snapshot therefore never relaxes the isolation the customer's container would have had anyway.

A revision that does not opt in starts exactly as today.

## 2. How a customer opts in

The app spec gains a `startup.snapshot` block beside track B's `startup.cache` and `startup.phases`. It has two ways to mark the snapshot point.

**Point "phase".** The app reaches the point by itself and announces it with a phase line:

```json
"startup": {
  "phases": "stdout",
  "snapshot": {
    "contract": "v1",
    "point": "phase",
    "phase": "snapshot_ready",
    "resume_path": "/snapshot/resume"
  }
}
```

- The app finishes loading, warms up, releases its KV cache, prints `SEMAPHORE_PHASE snapshot_ready end` (track B's phase line format, `<name> start|end`) and then **waits, serving nothing**, until the platform POSTs `resume_path`.
- `phase` defaults to `snapshot_ready`. This point needs `startup.phases: "stdout"`.

**Point "hook".** The platform tells the app when to get ready:

```json
"startup": {
  "snapshot": {
    "contract": "v1",
    "point": "hook",
    "pause_path": "/snapshot/pause",
    "resume_path": "/wake_up",
    "hook_timeout_s": 120,
    "max_bytes": 171798691840
  }
}
```

Hook paths may not carry a query string, so a vLLM app maps `/snapshot/pause` to vLLM's `/sleep?level=1` (and `/snapshot/resume` to `/wake_up` plus a reseed) in its own entrypoint or a small sidecar route.

- Once health passes, the platform POSTs `pause_path`. The app answers 200 once it is quiescent.
- In both modes, the platform POSTs `resume_path` after every restore. It also POSTs it after a checkpoint that was skipped or failed, so a first start never stays paused.
- `hook_timeout_s` bounds each call: 1–600, default 120.
- `max_bytes` refuses a snapshot larger than host plus GPU memory warrants: 1 GiB–1 TiB, default 160 GiB.

**Validation** (implemented):
- `contract` must be `"v1"`, and `point` must be `phase` or `hook`.
- Paths must be absolute URL paths. They may not be the health path or anything under `/_semaphore/resident/v1`, and pause and resume must differ.
- A field that belongs to the other point is refused, as are unknown fields.
- With the flag off, a spec that carries the block is refused. No app can rely on a feature the platform does not run.

## 3. What the customer must do (contract v1)

Setting `"contract": "v1"` is the customer's acceptance of these obligations. The validation error spells them out, and so will the docs.

1. **Release GPU memory that is not state before the point.** Free the KV cache, or put the engine to sleep: vLLM sleep level 1, or SGLang `release_memory_occupation`. Weights may stay on the GPU. Everything resident is in the snapshot, so its size and restore time follow from it.
2. **No open client connections at the point.** Listening sockets are fine. The snapshot is taken before any session, and the platform holds traffic until resume. Outbound connections to model hubs, telemetry or databases must be closed and reopened on resume.
3. **Reseed random number generators on resume.**
   - Every restored replica starts from the same memory, so without a reseed they would all draw the same sequence.
   - Requests that pass an explicit seed stay deterministic, and that is what the go/no-go protocol checks.
4. **Treat resume as a new process lifetime for anything time-based.** Clocks jump, timers fire late, and tokens or leases taken before the point may have expired.
5. **No secrets fetched for one replica only.** A snapshot holds memory, secrets included. Secrets loaded before the point belong to the revision, and changing them invalidates the snapshot (next section). Per-replica credentials must be fetched after resume.

If the app breaks these rules, the cost falls on that app: restores fail the protocol and fall back to a normal start. Nothing leaks to other orgs, because isolation does not depend on the contract.

## 4. Keying and isolation per org

**Key** (`snapshot.Key` with runsc facts):
- org, app, revision;
- image digest;
- revision config digest (command, environment, GPU set, cache path);
- secret version;
- GPU model, compute capability, SM count and count;
- driver and CUDA;
- for gVisor, the runtime and the **nvproxy driver ABI**.

A restore also checks the gVisor release. A mismatch on any of these is a miss with a reason code (`runtime_mismatch`, `nvproxy_abi_mismatch`, `tool_version_mismatch`, `driver_mismatch` and the others), never a wrong load.

**Storage:**
- Snapshots live in the org's scope only.
- They are encrypted per org and revision with the org's key path (ADR-119, unchanged from ADR-127).
- The host cache stores them under their key ([`pkg/agent/hostcache`](../../pkg/agent/hostcache), kind `snapshot`).
- A snapshot is never copied to, listed for, or restored into another org.

**Isolation at runtime:**
- Each restored replica is its own gVisor sandbox: a userspace kernel, the sandbox's own seccomp, and only nvproxy's allowlisted driver ioctls with `compute,utility` capabilities.
- On a shared host this is the ADR-131 boundary. A snapshot adds no new path between orgs: the restored memory is the org's own.

**Placement:** warm placement ([`warm_placement.go`](../../pkg/directory/appdir/warm_placement.go)) ranks a host holding the snapshot first. Its `SnapshotAllowed` policy admits:
- catalog engines on runc hosts (option E);
- opted-in customer revisions only on hosts that run the sandbox runtime ([`pkg/agent/sandbox_runtime.go`](../../pkg/agent/sandbox_runtime.go)).

**Catalog engines:** they keep runc + CRIU in the hardened option E profile ([`pkg/agent/hardening`](../../pkg/agent/hardening)) until gVisor passes its evaluation. Their snapshots are keyed without a runtime, so the two never share a key.

## 5. Platform flow (to build in C2)

1. **First start of a key:** a normal start under runsc. Health passes; then the phase line or the pause call marks the point.
2. **Checkpoint:**
   - The platform runs `runsc checkpoint --cuda-checkpoint-path /opt/semafore/bin/cuda-checkpoint`, with the binary bind-mounted read-only.
   - The image is uncompressed, in the staging store.
   - The store commits it with hashes, the manifest and the gVisor and ABI facts.
   - If the checkpoint fails, or the snapshot exceeds `max_bytes`, the platform POSTs resume and the replica serves normally, recording why.
3. **Later starts:**
   - The platform runs `runsc restore --direct-io=auto` into a fresh bundle, POSTs resume, waits for the same health check a normal start must pass (ADR-127 decision 2), then admits traffic.
   - Any refusal or failure is a normal start with a reason code (`snapshot.StartOrRestore`).
4. **Start timeline phases:** `runsc_checkpoint` and `runsc_restore` sit beside track B's phases.

## 6. Where the code plugs in (left for the integration merge)

All of these are in track B's files, which C1 does not edit:
- `pkg/appspec/startup.go`:
  - add `Snapshot *StartupSnapshot \`json:"snapshot,omitempty"\`` to `Startup`;
  - in `Startup.validate`, call `s.Snapshot.Validate(health, s.Phases)` and count `Snapshot` among the fields that make the block non-empty;
  - `ParseStartupSnapshot` then becomes unnecessary.
- `pkg/agent/app_replica.go`: next to `containerProfileArgs`, add `SandboxRuntime.DockerArgs(sharedHost, catalogEngine, gpus)`, and verify with `VerifySandboxRuntime` beside `verifyContainerProfile`.
- `pkg/appspec` `StartupConfigHash` does not need the snapshot block. The block changes how a start happens, not what the engine compiles.

## 7. Open questions for the paid evaluation

1. **Docker userns-remap with runsc.** Our daemon remaps users for every container. Whether runsc accepts a remapped spec is unverified, and gVisor refuses rootless restore. The likely answer is `--userns=host` for runsc containers, since gVisor sandboxes itself. This has to be proved, not assumed.
2. **Driver ABI.** The fleet keeps 595.112.13 (user, 2026-12-18: "Keep .13"; 595.112.07 is affected by CVE-2026-65152). runsc runs with the forced 595.112.07 ABI, and the evaluation must pass the protocol that way. See ADR-148.
3. **Per-engine overhead under gVisor:**
   - cold start;
   - prompt latency (the spike now records `generate_s` and `reference_generate_s` per runtime);
   - restore p50 and p95, compared with runc on the same VM and models.
4. **Engines nvproxy may not allow:**
   - CUDA IPC (`cudaIpcGetMemHandle` fails under checkpoint, gvisor/gvisor#16723);
   - multicast objects, which hang the freeze;
   - multi-GPU NCCL paths.
5. **The phase point with a sleeping engine:** whether vLLM's sleep plus wake keeps outputs bit-identical under gVisor. The ADR-127 output-equality criterion checks it.
