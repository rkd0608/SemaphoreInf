# Private Stage0 worker capture: source and CPU evidence

2026-11-05. [ADR-047](../adr/0047-private-stage0-worker-capture.md),
[component codec](stage0-component-state-codec.md), [remaining gates](wave2-closeout-checklist.md).

Later source extension: [ADR-048 / KV and host-copy evidence](ar-kv-component.md) supersedes the CPU-only
capture restriction for newly authored copy code. This document records the patch-21 CPU evidence;
CUDA remains unqualified and native target restore/publication remain absent.

The private native utility now reaches the real Stage0 component codec through the worker method and
pinned local UniProc RPC implementation. **31 focused checks and 815 full CPU checks pass**. All
**21 patches / 50 candidate files** reproduce; **46 Python sources** compile and pass Ruff/format.
Owner ledgers remain 82/883 and 21/305. Counts describe regression coverage, not qualification progress.

## What executes and what is isolated

Tests execute the actual native capture wrapper/local idle guard, actual worker wrapper, new capture
implementation, pinned UniProc collective RPC and execution-ownership mixin, output registry, Stage0
codec and source-owned state/cache classes. The MiniCPM model class body is AST-loaded with registration
and interface bases isolated; weights/constructor/device startup are not run. A selected owner is built
with real CPU tensors and resident request/session/slot maps. Loaded config and encoder dimensions are
test collaborators. Native pause/work status and device synchronization are collaborators, not a real
pause handshake, CUDA fence or running serving image.

The result is decoded with the actual detached codec. Prepared append state survives; scheduler and
worker resident requests, batch slots and the original model state remain intact. The capture code
does not abort requests or reclaim KV to satisfy cleanup predicates. Future tests use the real pinned
Future lifetime registry and refuse completed-but-retained objects until actual object retirement.

Negative cases cover unpaused/wait-pause cores, pending native work/batches, unrelated requests,
asynchronous scheduling, wrong model pins/parallelism/text config, pending model samples/execution/
vision work, wrong native session/mapping/audio dimensions/rank, failed output work and owner/input
changes at the synchronization callback. Result schema, stage identity, digest and promoted capability
claims refuse. Errors leave the resident source installed; no target is activated or capacity returned.

## Actual limits

- This is a **private native/worker capture entry**, with no frontend/public session capture API or
  checkpoint publication integration. It does not validate platform leases or heard frontiers.
- Captured state is still **CPU-only**. Real GPU tensors refuse in the existing codec; no device transfer
  or actual model inference continuation was exercised.
- The loaded native model revision must be explicit and match. The historical local-path launcher
  is not thereby attested; missing revision metadata will block capture.
- The private response cap is 64 MiB. Large contexts can exceed it; this is not measured profile sizing.
  UniProc does not provide a preemptive deadline merely because the call passes `timeout=4`.
- Native worker apply/install, AR paged KV/generators, Talker/Code2Wav state, complete delivery/heard
  composition, atomic activation and the independent whole-session release verifier remain missing.
- The exact image, full runtime/config/dependency checks, private heard-context proof, allocator profiles,
  reversible streaming pause, fault matrix and continuous useful-output hour remain open.

Candidate image remains null. Full recovery/GPU/capability flags remain false. The development
profile's manifest fingerprint was refreshed without changing deployment choices. No source upload,
image build, cloud/GPU use, new reservation/allowance, commit, push or publication occurred.

## Reproduce

Use [engine setup](../../engine/README.md), the exact source/dependency revisions and pinned processor
test input. The full CPU suite uses local threads, sockets and SHM and needs corresponding OS permissions.

```sh
make test-engine-state SEMA_ENGINE_SOURCE=/absolute/path/to/patched-vllm-omni \
  SEMA_VLLM_SOURCE=/absolute/path/to/reviewed-vllm \
  SEMA_ENGINE_PYTHON=/absolute/path/to/cpu-env/bin/python \
  SEMA_PROCESSOR_SOURCE=/absolute/path/to/processing_minicpmo.py
```

Focused target: `python -m pytest infra/engine/tests/test_stage0_worker_capture.py -q`, with
`SEMA_ENGINE_SOURCE` and `SEMA_VLLM_SOURCE` set. Recorded full result: **815 passed in 38.21 seconds**
in the same pinned Python 3.12 CPU environment as the component codec. No full upstream/image/GPU
suite was run.
