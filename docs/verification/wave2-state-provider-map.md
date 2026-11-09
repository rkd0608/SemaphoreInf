# Wave-2 selected state providers and feasibility result

Latest source checkpoint, 2026-11-06: **v0.28 / 29 patches / 56 files** implements the dedicated
Stage0 host-settlement route and [corrects its native append binding](settlement-hardware-result-20261106.md).
The v0.27 hardware attempt refused before capture/resume; the correction has CPU evidence only.
1,105 engine CPU and 164 harness tests pass. This changes the settlement implementation status;
the complete all-stage export/import/device application/activation path below is still missing.

2026-11-05. Source assessment for the [single-session V1 development profile](../../infra/engine/qualification/README.md),
following [scope control](wave2-scope-control.md). The profile and source map checkpoint is now concrete.
**There is no complete all-stage export/import/activation path to execute.** The first
[actual Thinker/streaming CPU component codec](stage0-component-state-codec.md) is now implemented.
Continue with actual selected-runtime survivors, device providers and all-stage composition.
The subsequent [private native/worker capture entry](stage0-worker-capture.md) reaches the codec while
preserving resident request state. Frontend-authorized capture/publication and worker apply/activation
are still unimplemented. Patch 22 adds explicit host-copy code and
[committed AR KV capture/detached logical pages](ar-kv-component.md); CUDA execution remains unqualified.
Patch 23 adds [isolated native target reservation/copy/discard](native-kv-target.md) with actual allocator
algorithms on CPU. It requires a separately supplied Request; metadata/RNG, worker registration,
native restore control, other-stage apply and all-stage activation remain missing.

Patch 24 adds [native AR metadata capture and RNG staging](native-ar-request-state.md). Native request/
worker constructors and advanced private RNG feed the isolated KV target. Process RNG, scheduler
waiting state, worker registration and all-stage application/activation are still not installed.
The actual native WorkerWrapperBase binding is corrected; prior direct-handle fixtures were narrower.

Patch 25 adds [quarantined parked AR installation](quarantined-ar-installation.md) and verified detach.
Native holding/deferred queues, waiting count and cached worker owners are installed with an empty
runnable batch; the normal native next-input path rebuilds its actual batch/page-table/sampling state.
The helper preserves pause/quarantine and refuses mixed masks. Native/public all-stage restore wiring,
Thinker/audio/device apply, process RNG application and all-stage activation/continuation remain open.

## Exact evidence boundary

Engine base `5917730a4b02aedb44d374173cdc1b10484ccd52` plus the existing 25 private patches in
[the manifest](../../engine/manifest.json); reviewed vLLM `5df63a7203cdb9328d824a27b682e77c7b9928be`.
Model `openbmb/MiniCPM-o-4_5`, revision `eb4141de24550a3a1a4082f718be58f46b761728`.
The [profile lock](../../infra/engine/qualification/single-session-v1.lock.json) fingerprints the manifest,
unchanged upstream deploy/YAML merge helpers, overlay and resolved output. The original profile freeze
added no source patch. Patches 20–25 add component codecs, host-copy code, private native/worker routes, isolated KV targets, request/RNG staging and quarantined parked AR installation; see their separate
evidence and limits. No image or full qualification flag is enabled. Source findings do not attest
installed image dependencies.

The offline resolver runs the pinned engine's actual OmegaConf wrapper and AST-selected upstream
inheritance/merge functions. It verifies single-session/stage capacities and explicit eager/codec
policies, preserving upstream sampling dictionaries. It does not instantiate native typed configs,
load remote processor code/weights, execute inference or validate CUDA state. The old 763 CPU engine
checks remain historical; the separate profile checks are not device evidence or progress percentage.

Initial profile-freeze validation on 2026-11-05: **5 profile checks pass** in the Python 3.12 CPU environment,
now with OmegaConf 2.3.0 / PyYAML 6.0.3 / antlr4 runtime 4.9.3. Ruff check and format pass for the new
tool and test file. The profile checker also verifies the existing 19-patch/file fingerprints and
reviewed vLLM files through the preparation verifier; that checkpoint did not rerun the full suite.
The subsequent Stage0 implementation reruns it: **784 pass**, as recorded in the component evidence.
Targeted test invocation, with the reviewed source directories supplied explicitly:

```sh
SEMA_ENGINE_SOURCE=/path/to/patched-vllm-omni \
SEMA_VLLM_SOURCE=/path/to/reviewed-vllm \
python -m pytest infra/engine/tests/test_qualification_profile.py -q
```

## Actual owners and provider status

Paths below are relative to the pinned engine checkout unless marked vLLM/platform. They identify
reviewed source owners; the full direct-field drift ledgers remain in
[Omni inventory](../../engine/state-owners.json) and [vLLM inventory](../../engine/vllm-state-owners.json).
This table is a lifecycle integration map, not a claim that direct fields enumerate all aliases.

| Component / actual source | Existing implementation | Missing save/restore or verification provider |
|---|---|---|
| Serving authority, input/delivery/heard frontiers: `engine/duplex/session/{engine_session,context,playback_ledger,history_calibration}.py`; model `duplex/{session,data_plane}.py` | Live session/task/request ownership, input continuation and playback/history accounting; platform epoch/receipt controls exist. | Bounded schema capturing a coherent native/platform frontier; staged nonemitting import, authority recheck and one atomic activation. Public transcript/history is insufficient. |
| Thinker state: `model_executor/models/minicpmo_4_5/duplex/stage0.py`, `_MiniCPMO45Stage0SessionState` | Patch 20 exports declared context/window/audio/prepared/terminator/speech state and restores a detached actual owner on CPU. Exact repeated tensor references survive; distinct aliased views refuse. Staged prefill/unfinished turns refuse. | Native settled capture/apply integration, CUDA copies, selected dynamic reanchor/alias support and actual model continuation. Local component binding is not a platform lease check or all-stage activation. |
| Streaming processor and audio encoder: same Stage0 state; `streaming_audio_encoder.py`, `StreamingAudioKVCache` | Patch 20 binds pinned processor source and mel/inherited extractor configuration, validates frontend state and captures explicit committed audio-encoder KV rows on CPU. Continuation of actual frontend methods and KV writes passes. | Attest real processor/Transformers assets and worker configuration; implement device transfer/fences. Opaque Transformers caches refuse. This is audio-encoder KV, not the AR model's paged KV. No full model continuation is qualified. |
| AR KV/scheduling/device inputs: vLLM `vllm/v1/worker/{gpu_model_runner,gpu_input_batch}.py`, scheduler/KV managers; Omni scheduler integration | Patch 22 validates native full-attention views and exports committed rows using the scheduler frontier, which can be ahead of cached worker counters. Patch 23 adds native fresh-page reservation, verified copy/readback and explicit zero/free discard; CPU attention against remapped KV passes. Patch 24 captures native/worker metadata and reconstructs detached native requests/private RNG; process RNG stays staged. Patch 25 registers parked AR owners/queues/counts without activation; native next-input InputBatch rebuild passes on CPU. | Native/public all-stage restore wiring, process RNG application, remaining position/device state and other-stage apply, coordinated activation and actual model continuation. Hardware/layout compatibility and full-size transport/workspace budgets remain unqualified. Portable images omit source page IDs. |
| Talker: `minicpmo_4_5_omni_tts.py`, `MiniCPMO45OmniTTSForConditionalGeneration`, `TalkerCodecDeviceState` | `_request_audio_states`, `_request_condition_states`, `_request_codec_device_states`, codec step/history/RNG-related owners; `inspect_session_state` and `settle_finished_request_state`. | A real state codec plus request/sampling/RNG reconstruction. Finished-request retirement is destructive cleanup, not export. At a fully drained boundary, prove per-request state is absent; otherwise save it. Weight normalization/loading helpers are not session restore. |
| Code2Wav: `minicpmo_4_5_code2wav.py`, `_RequestState`, runtime prompts; `batched_token2wav.py`, `BatchedToken2WavState`, `PromptFeatures` | Per-request cache epoch/chunk sequence, prompt identity/WAV, flow/HiFT tensor caches, setup/reference assets and live backend. Partial reference retirement and ownership checks exist. | Typed flow/HiFT state and exact prompt-content reconstruction, bounded asset verification and cache-epoch/chunk-frontier validation. Local temp paths cannot be checkpoint identities. Drained per-request caches can be omitted only with explicit absence evidence and correct next-turn reconstruction. |
| Executor/worker/SHM/output transport: engine/worker ownership and connector hooks in patches 3–19 | Partial local idle observations, SHM closure, async/Future tracking, optional local output-prefix receipts. | Composed settled-boundary proof across all stages/processes; durable delivery reconciliation and pending-output policy. Never pickle threads, sockets, Futures or SHM handles. Restore fresh channels after payload retirement; a local send completion is not a peer/heard receipt. |
| Checkpoint objects: platform `pkg/checkpoint/` | Encrypted object storage, manifest-last publication, indexed/versioned artifacts; local emulated S3/KMS evidence. | Wire real engine capture/apply into supervision and restore authorization; complete component manifest and size/pin validation. Storage can preserve bytes but cannot manufacture absent engine state codecs. |
| Final release/activation | Exclusive idle-turn barrier and selected cleanup hooks; native release default remains conservative. | Independent whole-session absence verifier and all-component restore verifier; reject incomplete/corrupt/stale-owner targets before emitting or returning capacity. No positive inference from a closed socket or successful model cleanup. |

## Shared assets and deliberately excluded paths

Model/tokenizer/processor code, immutable weights and verified static reference assets are pinned shared
assets, not copied wholesale as session state. Mutable processor instances, audio caches, prompt content,
sampling generators and delivery state are session components. Fixed input buffers/device workspaces
are rebuilt on the destination and must not retain old-session data; their live bindings still need
verification. A reference asset is reusable only after content/model/config identity checks.

Optional codec graphs/slot pools and Thinker audio/vision graphs are explicitly requested off in this
profile. This reduces the selected implementation scope only after actual startup/worker observations
confirm the objects are absent. The source's `_capture_duplex_audio_graphs` invokes
`build_audio_cuda_graph`; the latter consults `duplex_audio_encoder_cuda_graph`, while the underlying
builder also checks eager policy. Both are set explicitly to avoid relying on a single outer flag.
No graph teardown patch is promoted into a reversible restore implementation. Custom processors,
MRv2, NPU/ROCm and distributed layouts stay outside this first path.

## Concrete feasibility result and bounded build order

There is no evidence here that the selected path is impossible. There **is** a missing core
implementation: a coordinated state codec and target activation protocol over the owners above.
The existing idle barrier, field inventory and cleanup controls cannot supply it. Calling model
weight loaders, serializing conversation text, using FakeEngine or treating empty unknown fields as
success would not test the selected recovery promise.

1. **First CPU component implemented:** [typed Stage0 codec](stage0-component-state-codec.md) preserves
   actual owner context/window/append state, binds the pinned frontend and explicit audio cache, and
   restores a detached candidate. Sixteen focused checks pass; all-stage recovery remains open.
   Private native/worker capture now reaches that codec; explicit host copies are authored. Frontend
   capture/publication, worker apply/device restore, dynamic state/aliases and real dependency attestation are still
   required before calling it a complete selected-runtime provider.
2. At the selected between-turn barrier, observe complete AR request/generator and Talker/Code2Wav lifetimes
   in the integrated runtime. Carry surviving state forward through explicit providers; prove absence
   for drained state. This determines exact KV export/remap work instead of assuming every allocation
   is checkpoint content. The selected KV data component and isolated native page reservation/copy are
   implemented. The selected native request/private RNG provider is now implemented, with process RNG staged. Quarantined AR registration/queue restoration and native next-input preparation now work on CPU.
   Native/runner all-stage wiring, process RNG, model/audio/device application and activation remain missing. CUDA allocation/copy semantics require a bounded device engineering check
   after its image/harness exists; CPU success cannot establish them.
3. Compose complete component capture with delivery/heard frontiers and a fresh nonemitting target.
   Validate all pins/sizes/authority, apply every component, recheck lease, activate once, then continue
   inference. Partial import, stale authority and corruption must never activate. Only this complete
   path can advance the all-stage round-trip gate.

The original full-run contract still includes reversible streaming pause, private heard context,
measured admission profiles, honest release and integrated hour/fault evidence. The between-turn codec
milestone does not waive those. Native typed configuration/worker attestation and integration remain
open. No paid GPU run, image build, source upload or additional allowance was approved or performed.
