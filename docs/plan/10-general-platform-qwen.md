# 10 — General platform path and Qwen3-Omni onboarding (Gate D)

> **Superseded in direction, 2026-11-07, by [plan 11](11-black-box-app-platform.md) ([ADR-056](../adr/0056-black-box-realtime-app-contract.md)).**
> M1–M3 are reused: the restart release becomes the black-box recycle, and the package becomes the
> opt-in tier's descriptor. The Qwen smoke rerun is on hold until Qwen can run as a black-box app.

Adopted 2026-11-07 by user decision (see [scope control](../verification/wave2-scope-control.md)).
MiniCPM-o Gate A work is paused; its proven results stand.

## The goal in one sentence

A customer brings a realtime model as **one declared package**, and the platform serves it end to end
(API → control plane → agent → runner → engine on GPU → close and release) with **no model-specific
platform code**. We prove it by onboarding **Qwen3-Omni** and reporting what breaks.

## What already exists (verified 2026-11-07)

- **Control plane, gateway and agent** (`sema-cp`, `sema-gateway`, `sema-agent`): session
  create/status/close with Postgres ownership, admission and placement; mutual-TLS agent RPC carrying
  media. Proven locally against a fake engine.
- **Runner** (`semaphore_runner`): talks to the engine's realtime WebSocket. `sema-agent
  --engine-config` already selects real mode.
- **Capability negotiation** (`semaphore_adapters.negotiation`): driven only by engine capability
  flags. The name-branching guard forbids branching on model names. No MiniCPM-specific code sits on
  the platform path.

## What is missing

1. **No model package.** Nothing describes a model to the platform: which engine and deploy config
   to launch, on how many GPUs, the session template, the capabilities and how sessions are released.
   Today an operator hand-writes the engine JSON and starts the engine by hand.
2. **No release path for ordinary models.** Real mode never frees capacity without a native release
   check, and only MiniCPM-o has one. Every other model would hold its slot forever.
3. **Nothing has served a real model through the platform path on GPU.** The GPU harness is
   MiniCPM-shaped: its frozen profile, patched engine and probe all assume MiniCPM-o.

## Qwen3-Omni facts (pinned engine `5917730a`)

- Model `Qwen/Qwen3-Omni-30B-A3B-Instruct`, revision `26291f793822fb6be9555850f06dfe95f2d7e695`, not
  gated.
- Engine deploy config `qwen3_omni_duplex.yaml`, built on `qwen3_omni_moe.yaml`. Default layout is
  **two GPUs**: the Thinker on GPU 0, the Talker and Code2Wav on GPU 1.
- Duplex mode is concurrent input with interruptible turns: voice activity detection or a client turn
  commit. It is not model-native turn-taking.
- Uses named speakers, not reference voice audio (`ref_audio` is refused).
- Supports barge-in, resume and audio truncation.

## Milestones

| | What | Where | Done when |
|---|---|---|---|
| **M1** | **Model package** format and validator. Packages for Qwen3-Omni and MiniCPM-o. Platform code reads packages only. | CPU | Both packages validate; the conformance suite and the name-branching guard pass; tests cover refusals. |
| **M2** | **Generic release** for models without a native check: stop the dedicated engine process, confirm GPU memory returned to its baseline, relaunch from the package, then free capacity. Labelled honestly as a process-restart release. | CPU | The agent can release a real-mode session for any package; tests cover partial failure (capacity stays held). |
| **M3** | **Package-driven GPU harness:** launch the engine from the package on N GPUs; a generic probe (session from the package template, real question, real reply, playback ACK, close and release per the package) plus an optional continuous session. | CPU, then GPU | CPU canaries pass in the exact image. |
| **M4** | **Qwen3-Omni on 2× H100:** a smoke run, then a 10-minute continuous session. | GPU | A report of what broke, plus Gate D metrics: hours and lines changed per layer. |
| **M5** | Full stack on GPU: control plane, agent and gateway together with the real engine. | GPU | Later; needs Go binaries and Postgres in the GPU environment. |

**Spend.** Each M4 run gets its own authorization and is reported before the next. Approximate
envelopes at list rates (2 × $7/h GPU): smoke about $6, the 10-minute continuous run about $10.

## Rules

- No engine patches for Qwen unless a failure proves one is needed, and then only with the user's go-ahead.
- No model names in platform code. Model facts live in packages.
- Unsupported capabilities are declared and refused honestly, never faked.

## Progress

**M1 done (2026-11-07, CPU).**
- `adapters/src/semaphore_adapters/model_package.py`: a strict, bounded package format plus
  `engine_config()` (the runner's existing `--engine-config` document) and `serve_command()`.
- Packages: `adapters/packages/qwen3_omni.json` (2× H100, bundled `qwen3_omni_duplex.yaml`,
  client-commit turns, named speakers, process-restart release) and `adapters/packages/minicpmo_4_5.json`
  (1× H100, frozen profile pinned by digest, patched engine, native-verified release).
- Every package field is pinned or validated, and declarations must agree with the session template:
  - a model without native turns cannot auto-respond;
  - no reference voice audio may be embedded;
  - a native-verified release must name its verifier.
- The runner's own config loader accepts both packages' output.
- A test keeps model names out of the runner, the package loader and negotiation.
- 87 adapter tests pass; lint passes.

**M2 done (2026-11-07, CPU).** `pkg/agent/engine_restart.go`: an `EngineSupervisor` owns one
dedicated engine process group.
- **Startup:** it records the GPUs' idle memory baseline before the first launch, and accepts
  sessions only once the engine is healthy.
- **Release:** a finished session is released by restarting:
  1. stop the whole process group (SIGTERM, then SIGKILL);
  2. require every owned GPU back within tolerance of its baseline;
  3. relaunch and wait for health.
- **Failure handling:** any failure leaves the engine stopped, so capacity stays held. The
  supervisor refuses to relaunch onto a device that still holds memory.
- **Agent wiring:** `PythonRuntime.Stop` uses it for process-restart packages. It still asks for a
  native stop first, but does not count it as proof. It refuses while another live session shares
  the engine, and a repeated stop is a no-op.
- **CLI:** `sema-agent --engine-launch plan.json` turns it on. The plan comes from
  `python -m semaphore_adapters.model_package launch-plan`, which checks the deploy config against
  the package (bundled name or pinned digest) and sets `CUDA_VISIBLE_DEVICES` to the package's GPU count.
- **Field sync:** the plan's fields are asserted identical on the Python and Go sides.
- **Tests:** 7 Go tests (real child processes, a fake GPU) and 5 more Python tests. The full Go
  suite passes with `-race`; agent coverage is 82% (floor 75%); 92 adapter tests pass.

**M3 done (2026-11-07, CPU).** A package-driven GPU harness with no model-specific code.
- **`cmd/sema-enginectl`:** the agent's `EngineSupervisor` behind a token-protected loopback
  endpoint (`validate`, `serve`, `POST /restart`, `GET /status`). GPU runs therefore exercise the
  agent's real release code. It ships as a static Linux binary built at bundle time.
- **`infra/validation/package_job.py` (in container).**
  - *prepare (CPU):* validate the package, download the pinned model snapshot and stimulus, build
    the launch plan, run `sema-enginectl validate`.
  - *gpu:* check the GPU count and type against the package, start the engine under the supervisor,
    run a 90 s session from the package template, release it by restart, then run a second session
    in the same slot (60 s for smoke, 600 s for continuous), stop, and report the GPUs afterwards.
- **`infra/validation/package_run.py` (local launcher).**
  - plans offline, and claims a single-use authorization pinned to the package's SHA-256;
  - allocates exactly `<gpu_type>!:<count>`, so no silent H200 upgrade;
  - records provider status before every cleanup, and never allocates a GPU after a failed prepare.
- **`probe.continuous_soak`:** accepts a package session template, used exactly as declared.
- **Tests:** 9 harness tests, including the bundle importing under image-like conditions; 2 Go
  tests for the CLI; 1 template test. All suites pass: 315 validation, 92 adapter, Go with `-race`.

**Qwen smoke plan (offline, no cloud):** `H100!:2`, CPU 1,800 s, GPU 2,100 s, envelope
**$8.916667** (cumulative $150.143333 if run). The continuous scenario is $11.25.

**Unproven until the GPU run:**
- that the engine's duplex realtime endpoint behaves for Qwen as our runner expects;
- Qwen's load and restart times;
- whether 64 GiB of host RAM is enough to load it.

## M4 smoke attempt 1 (2026-11-07): harness bug, no Qwen code ran on GPU

[gpu-qwen-smoke-20261107.json](../verification/gpu-qwen-smoke-20261107.json).

- **CPU prepare passed.** The package validated, the pinned Qwen snapshot downloaded in 159.8 s,
  the engine's bundled `qwen3_omni_duplex.yaml` was found, and `sema-enginectl validate` passed.
- **The GPU phase failed at once,** with `PermissionError` on `bin/sema-enginectl`. The bundle
  upload does not keep file modes, and each phase runs in a fresh container; only the CPU phase had
  set the executable bit.
- **Cleanup:** both sandboxes terminated.
- **Fix:** `enginectl()` sets the bit before every use, and the engine start now sits inside the
  error handling, so a start failure still records the GPUs. A regression test reproduces the
  unexecutable binary.
- **Spend:** the claim keeps its $8.916667 reservation (cumulative $150.143333, not billed spend).

