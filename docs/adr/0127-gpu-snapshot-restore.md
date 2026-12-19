# ADR-127 — GPU snapshot restore for cold start and clean recycle

Status — direction accepted by the user, 2026-12-05 ET ([Plan 31](../plan/31-scale-and-robustness.md)
M3). Promotes Plan 24 B5 from an idea to the selected cold-start approach, **subject to a
go/no-go** after a desk study and one time-boxed GPU spike (paid, fresh approval). Not built.

**Amended by [ADR-153](0153-modal-level-cold-start.md) (user, 2026-12-18).**
- The spike starts now, in parallel with the startup-cache and image work; restore then runs on the ADR-131 warm host pool.
- Snapshots become one of three layers, alongside prepared engines and startup caches.
- Engines provide sleep/wake and pause/resume hooks.
- The safety rules and go/no-go criteria below are unchanged.

**Amended (user, 2026-12-18: "I like the gVisor option. So lets build it"). Runtime per tenant class.**
- **Customer containers:** snapshot and restore through gVisor `runsc --nvproxy` (`runsc checkpoint` after the engine pause hook and the CUDA checkpoint API; `runsc restore`). The containerd/CRIU mechanism below is not used for customer code.
- **Semafore catalog engines:** runc + CRIU + `cuda-checkpoint` in a hardened container with no user namespace (option E), until the gVisor path passes its evaluation.
- **Dropped:** restoring into a userns-remapped container (option A).
- A snapshot records its runtime (runc/CRIU or runsc), the tool versions and, for runsc, the nvproxy driver ABI; a restore on a different runtime, version or driver is a miss that falls back to a normal start with a reason.
- The go/no-go criteria below are run once per runtime.
- **runsc on the fleet driver (user, 2026-12-18: "Keep .13").** The host driver stays 595.112.13 (ADR-148; 595.112.07 is affected by CVE-2026-65152, NVIDIA bulletin 5950). runsc runs with `--nvproxy-driver-version=595.112.07`. The manifest records the ABI (`nvproxy_abi`) and that it was forced (`nvproxy_forced`). An operator override for another driver is recorded too (`nvproxy_override`). The runsc go/no-go must pass on 595.112.13 with the forced ABI.

## Context

- vLLM startup is 56.9 s, about 87% of the 65.4 s vLLM recycle (Phase 2b, `--enforce-eager`).
- Deploy to ready is 164–282 s in single samples; on a new VM it includes boot and enrollment.
- ADR-089's `reuse` default avoids reloads between normal sessions, but `restart_after_session`,
  abnormal endings, new replicas and scale-up all pay the full start.
- Modal's public writing describes memory snapshots, including GPU memory, as a main cold-start
  lever. We cannot match a large shared warm pool economically at our size, so restoring state
  is the better lever for us.

## Decision

1. **Snapshot after ready, before any session.** When a replica first passes its health check
   and its declared warm-up (ADR-130), the agent checkpoints the container: CRIU for process
   state and NVIDIA `cuda-checkpoint` for GPU memory.
2. **Restore instead of start.** New replicas, scale-up and recycle restore that snapshot. A
   restored replica still passes the gateway probe before admission.
3. **Clean state between sessions without a restart.** Restoring a pre-session snapshot gives the
   isolation of `restart_after_session` at restore cost. It becomes the implementation of
   ADR-089's verified-reset tier for black-box apps.
4. **Black box.** No model code. Apps opt out (`snapshot: false`) if restore breaks them.
5. **Own the runtime integration, not a runtime.** Docker checkpoint is experimental, so the
   agent calls containerd and runc directly for create, checkpoint and restore. No custom
   container runtime is built; lazy image loading uses an existing snapshotter (SOCI, stargz or
   nydus) once hosts are shared (ADR-131).

## Safety rules

- A snapshot holds the app's memory, including secrets and weights. It is encrypted per
  revision with the org's key path (ADR-119), stored only in that org's scope, and never restored
  into another org, revision, image digest or secret version.
- Restore requires the same GPU model, driver version and CUDA runtime as the snapshot; any
  mismatch falls back to a normal start and records why.
- A snapshot is taken only before any session, so no customer session data is captured.
- Snapshots are invalidated when the revision, its secrets or the worker image change.

## Go/no-go criteria for the spike

On vLLM and one voice model, on the selected GPU class:
- restore succeeds 30 of 30 times, and the restored replica's first output matches a fresh
  start's under fixed seeds;
- restore time p50 and p95, snapshot size and NVMe read rate are recorded;
- multi-process apps (vLLM's engine-core process) restore correctly;
- the target in Plan 31 §3 (vLLM-class recycle ≤10 s p50) is reachable, or the measured number
  is recorded with the reason it is not.

## Consequences

- Restore time is bounded by snapshot size and local disk speed; world models with large GPU
  footprints may gain less (Plan 24 §4).
- The agent gains a containerd dependency and a snapshot store per host.
- If the spike fails, Plan 31 M3 falls back to warm host pools (ADR-131), weight caching and
  removing `--enforce-eager` where apps allow.
