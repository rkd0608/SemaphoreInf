# Single-session V1 development profile

Frozen 2026-11-05 for the [bounded state-lifecycle milestone](../../../docs/verification/wave2-scope-control.md).
This is an engineering configuration, **not a GPU-qualified or production-ready profile**.

- [Overlay](single-session-v1.overlay.json): explicit choices over the pinned upstream deployment.
- [Resolved deploy](single-session-v1.resolved.json): self-contained JSON accepted by the upstream
  OmegaConf YAML reader; inheritance resolved, only the CUDA platform block retained.
- [Provenance lock](single-session-v1.lock.json): model/source pins and file fingerprints.
- [State-provider map and feasibility result](../../../docs/verification/wave2-state-provider-map.md).

## Selected path

MiniCPM-o 4.5, local V1 duplex, one session, three colocated stage processes on one intended NVIDIA
H100 80GB, one replica per stage, TP1/PP1/DP1. No MPS. Streaming async-chunk remains enabled;
AR scheduler async scheduling is explicitly disabled. The initial save boundary is **between turns**,
with new input fenced and all relevant workers/transfers settled. Streaming pause remains a separate
full-qualification requirement. No support for other hardware/platforms, model runners, parallel layouts,
custom logits processors, migration or concurrency is inferred from this profile.

Every stage requests eager execution. Thinker HF overrides explicitly disable encoder, vision and
duplex audio CUDA graphs and incremental fbank. Shared connector extras disable HiFT/CFM/Code2Wav
encoder graphs, slot pools, row-offset merge, fused CFM and reference prefetch. These are intended
policies; runtime absence of graph wrappers, exact connector propagation, task drains and effective
worker flags still need verification. Private retirement/output-prefix/executor ownership flags remain
at their existing off defaults. This artifact does not activate those controls or establish their
propagation to all stages. CPU dictionary checks are not a startup guard against an unsupported host.

Pipeline dtype is explicitly BF16. Native Code2Wav construction requests FP32 with TF32 off and
float16 disabled. AR sampling dictionaries and 25-frame codec chunks/3-frame left context are inherited
unchanged. Different scheduling/graphs/precision can change timing, output and memory; fresh quality,
cadence and resource measurements are required. No parity or economical serving claim is made.

Thinker context cap 40,960 is a selected request limit, **not verified against the pinned remote model's
typed configuration yet**. Talker 4,096 and Code2Wav 65,536 are inherited. Media limits remain inherited;
this does not qualify every combination within those limits. GPU utilization knobs (.55/.15/.18) and
Talker 4-GiB KV cap are inherited engineering settings. They are not measured admission profiles, cannot
be added into a memory guarantee, and may require adjustment after actual profiling.

## Reproduce locally

Use the CPU environment described by `infra/engine/cpu-requirements.txt`, including the engine's actual
OmegaConf wrapper dependency. The tool verifies the reviewed patched engine and vLLM sources before
executing unchanged, AST-selected upstream inheritance helpers. It never initializes the serving engine.

```sh
python tools/freeze_wave2_profile.py \
  --source /path/to/patched-vllm-omni \
  --vllm-source /path/to/reviewed-vllm
```

Default mode checks artifacts without changing them. `--write` regenerates the resolved deploy and
lock after a deliberate overlay edit. Neither command builds an image, launches a service, allocates
compute or changes the historical validation launcher/pins. That launcher still lacks an explicit deploy
argument; wiring this file into an exact future image is unfinished. No GPU request should be made
from these files alone.

The freeze executes upstream YAML inheritance, not native typed config construction, pipeline/platform
finalization, HF config/default validation or worker startup. Those checks require the integrated runtime.
The lock deliberately keeps runtime attestation, implemented state round trip and GPU qualification false.
The subsequent [CPU Stage0 component codec](../../../docs/verification/stage0-component-state-codec.md)
refreshes the manifest fingerprint only; it does not satisfy the complete state-round-trip flag.
The [private native/worker capture route](../../../docs/verification/stage0-worker-capture.md) likewise
refreshes that fingerprint only. It requires explicit loaded revision metadata; the historical launcher
and this development profile are not runtime-attested by the new entry.
The later [KV/host-copy component work](../../../docs/verification/ar-kv-component.md) authors explicit
CUDA-to-host readback code, without executing it on hardware. Restores are still detached CPU components;
native request/RNG/device restoration and full-profile resource/transport sizing remain open.
Patch 23 adds [isolated native KV target reservations](../../../docs/verification/native-kv-target.md)
with verified copy/discard, but requires a supplied native Request and has no worker registration or
all-stage activation. Resolved profile choices are unchanged; the lock tracks the new manifest.

Patch 24 adds [native request metadata/private RNG staging](../../../docs/verification/native-ar-request-state.md)
and corrects real native worker-wrapper binding. Worker/scheduler installation, global RNG application,
audio-stage/device apply and activation remain absent. The lock is refreshed for source provenance;
no deployment choice, hardware qualification or compute permission changes.

Patch 25 adds [quarantined parked AR installation](../../../docs/verification/quarantined-ar-installation.md)
and native next-input batch preparation on CPU. Mixed prompt masks refuse installation. Native/public
all-stage restore wiring, model/audio/device apply, process RNG and activation remain absent. This
refreshes manifest provenance, not deployment choices or hardware/compute qualification.
