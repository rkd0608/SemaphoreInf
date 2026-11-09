# 11 — Black-box realtime app platform (base tier)

Adopted 2026-11-07 ([ADR-056](../adr/0056-black-box-realtime-app-contract.md)). It replaces the
model-specific direction of [plan 10](10-general-platform-qwen.md), whose M1–M3 pieces are reused.

## The promise

A customer brings **any realtime model as a container**, writes one app spec, and gets a session
endpoint. We never ask what engine or architecture is inside.

## What the customer writes (the app spec)

```json
{
  "name": "my-voice-model",
  "image": "registry.example/acme/voice@sha256:…",
  "command": ["python", "serve.py"],
  "port": 8000,
  "protocol": "websocket",
  "health": {"path": "/health", "startup_timeout_s": 900},
  "gpu": {"type": "H100", "count": 1},
  "sessions_per_replica": 1,
  "session": {"idle_timeout_s": 120, "max_duration_s": 7200},
  "recycle": "restart_after_session",
  "scaling": {"min_warm": 1, "max_replicas": 4}
}
```

## What the platform does

1. **Route.** A client connects to `/v1/apps/<app>/sessions`. The control plane admits the session
   onto a replica with a free slot. The gateway pins the connection there for its whole life and
   proxies bytes without interpreting them.
2. **Capacity.** It never exceeds `sessions_per_replica`. With no free slot, the session queues
   briefly, then is refused clearly.
3. **Warm pools.** It keeps `min_warm` replicas loaded, because realtime models take minutes to
   start, and scales up to `max_replicas` on demand.
4. **Lifecycle.** A session ends on client close, idle timeout or maximum duration. The replica is
   recycled per policy. `restart_after_session` is the default: stop the container, confirm the GPU
   is back at its idle baseline, start again (plan 10, M2).
5. **Metering.** It records session-minutes per app and tenant.

## Milestones (CPU first; every GPU run needs the user's go-ahead)

| | What | Done when |
|---|---|---|
| **B1** | App spec: Go type, validator, examples (echo, Qwen3-Omni, a non-vLLM model) | Specs validate; refusals are named; no model names in platform code |
| **B2** | Agent runs replicas from an app spec, using the existing supervisor and restart release | An echo app runs, serves, recycles and is reaped locally |
| **B3** | Pass-through gateway with session admission, pinning, end detection and metering | A WebSocket client talks to the echo app through the gateway; capacity and recycling are enforced |
| **B4** | Warm pool and simple scaling | Warm replicas are ready before sessions; queued sessions trigger scale-up |
| **B5** | Black-box proof runs on GPU: Qwen3-Omni in vLLM-Omni's own container, then a model from a different stack | Each onboarded by writing only an app spec; report what broke |

## What stays opt-in

- the protobuf runner and session protocol;
- the playback ledger;
- pause/resume and checkpoints;
- packing profiles;
- MiniCPM-o engine work.

## Not in scope yet

Multi-tenant isolation hardening, private registries, multiple regions and billing integration.
These are required product work, tracked separately.

## Local progress, 2026-11-07

B1's validator, CPU echo and pinned Qwen specs are implemented. The other-stack
model example remains with B5, so B1 is not fully complete.

B2 is implemented: `pkg/agent/app_replica.go` runs containers or explicit CPU dev
commands through the existing supervisor; `cmd/sema-app` provides a standalone
local control command. The real Docker echo path served text/binary WebSocket
traffic, restarted into a fresh instance, stopped and was removed. The full Go
race suite and vet pass. See [B2 evidence](../verification/black-box-app-replica.md).

B3's local WebSocket path is implemented: a declared-capacity authority admits and
pins sessions, the gateway proxies application bytes, timeouts/disconnect end the
session, a synced local journal meters usage, and automatic recycling waits for
all active sessions to drain. The actual CPU Docker and command-composition proofs
pass. See [B3 evidence](../verification/black-box-app-gateway.md) for scope/limits.
The command is `sema-app gateway`; admitted management recycle refuses busy replicas.

B4's local pool is implemented and proved on two actual CPU Docker containers:
ready-before-serving warm startup, queued scale-up, bounded owners, pinned live
sessions during surplus removal, zero-warm support and joined cleanup. The gateway
command honors the app scaling spec; preallocated device/port groups remain
operator-owned. See [B4 evidence](../verification/black-box-app-pool.md).

B5 real-model proof preparation is next. The authority remains in memory and local
to one process; durable multi-node wiring, HTTP-stream/WebRTC modes, crash recovery
and GPU/production qualification remain open. No hardware capability changed.

## B5 preparation, 2026-11-08

The provider-native container-entry path now passes inside an actual pinned CPU
image. Outer image/container ownership is distinct from in-container process
restart/GPU-baseline ownership; no Docker-in-Docker or GPU development-mode bypass
is assumed. The Qwen native client contract and proposed offline run envelope are
pinned. The outer provider launcher and voice-probe orchestration remain to be
implemented/tested; the plan is explicitly not launch-ready. No provider/GPU run,
authorization claim or allowance change occurred.
See [container-entry preparation](../verification/container-entry-preparation.md).

## B5 executable preflight, 2026-11-08

The outer provider launcher and native voice-probe orchestration are implemented
and pass local/fake-provider safety checks, a real local WebSocket test, full Go
race/vet and all 335 validation tests. The updated contained runner passes its
actual pinned CPU-image test. The refreshed single-claim plan is implementation-
ready, with actual provider CPU/GPU checks and fresh approval/credentials still
pending. See [preflight and exact proposal](../verification/app-launcher-preflight.md).
No provider allocation, authorization claim or allowance change occurred.

## B5 run 1 and fix, 2026-11-08

Run 1 failed at engine startup before weights loaded. vLLM-Omni re-fetched the repo ID without its
revision, which offline resolved `main`. Cleanup was confirmed. The fix serves the pinned local
snapshot path, with the public name set by `--served-model-name`. The launcher refuses a spec that
serves by name, and CPU prepare checks the snapshot.

A rerun plan is prepared and validated offline but not run. It needs fresh approval. See the
[preflight B5 sections](../verification/app-launcher-preflight.md).

**Onboarding lesson for the base tier:** an offline engine must be given the exact local weights it
should serve. A repo ID plus revision is not enough when the engine does its own fetch.

## B5 rerun, 2026-11-08: PASS for Qwen3-Omni

The rerun passed on 2×H100 with the unmodified vLLM-Omni image and only an app spec.
- It produced two native voice sessions through the gateway.
- One automatic restart came between them, with both GPUs back at their idle baseline.
- It wrote two usage records, and cleanup was confirmed.

B5 is not complete until a model from a different stack passes. Durable multi-node control is the
largest remaining product gap. See
[the result](../verification/app-launcher-preflight.md#b5-rerun-result-2026-11-08-pass-base-tier-serving-and-restart-reuse).
