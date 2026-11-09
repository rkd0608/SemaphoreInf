# Experimental vLLM-Omni extension

Current candidate, **2026-11-07: v0.56 / 57 patches**. v0.55 passed the exact-H100 gate including
mandatory native release (one short session). Patch 0057 adds one value-free log line per Stage-0
duplex window compaction for Gate A observability (no behaviour change, CPU-tested only). Gate A
(continuous 3,600 s) and slot reuse remain open; see
[the Gate A plan](../docs/verification/gate-a-plan.md). The frozen profile is unchanged, and the
candidate image is still null. Next patch is **0058**. Exact all-stage restore is parked.

The entries below are historical and retain their original evidence scopes.

Latest source: **v0.44 / patch 45** adds Talker KV capture. It goes through the reviewed AR KV codec with a
Talker binding, routed from the paused stage-1 core. CPU-tested only.

Patch 44 adds the [Talker model-state component](../docs/verification/talker-model-state-component.md):
- read-only capture of the stage-1 audio state, committed condition and `CodecState` slot row;
- strict staging, plus all-or-nothing install and discard on CPU;
- read-only Code2Wav boundary evidence;
- paused-core routing for both.

All of this is CPU-tested only. Patches 41–43 add the idle-listening boundary and readiness evidence.

Earlier: **v0.39 / patch 40**, from the 2026-11-06 [hardware campaign](../docs/verification/wave2-campaign-20261106.md).
Patches 32–40 make the following changes:
- profile-bounded component transport with exact element pricing;
- a read-only settlement precheck;
- exact inventory compaction and structural scan diagnostics;
- the duplex-window AR KV layout;
- OmniRequest and window request fields;
- canonical request identity;
- an audio-derived scalar bound.

On exact H100, all three private components capture and resident resume passes. Post-resume continuation after
settlement and capture is not yet demonstrated. 1,225 engine CPU tests pass.

Earlier: **v0.30 / patch 31** adds [bounded turn-latch evidence](../docs/verification/turn-latch-readiness-evidence-20261106.md)
to the same refusal: committed latch flags, terminator role classes and a non-blocking classification
of an already-completed pending sample with its detached native post-commit latch. Diagnostic only;
guards, owners and the profile are unchanged, and no GPU result is claimed.

Previous source: **v0.29 / patch 30** adds [read-only worker readiness diagnostics](../docs/verification/worker-readiness-diagnostics-20261106.md).
Native failures report each blocked predicate and check phase; the validation bridge retains failure.
The v0.28 H100 refusal remains unresolved. No changed-source GPU qualification is claimed.
All 1,122 engine CPU tests and 194 validation tests pass; all 30 patches / 56 files reproduce.

Latest correction: **v0.28 / patch 29** binds settlement to the native outer append metadata and
exact inner media alias. The [v0.27 hardware attempt](../docs/verification/settlement-hardware-result-20261106.md)
refused the earlier incorrect media-field check before capture/resume; all owned containers terminated.
The exact whole native row builder reproduces that failure locally. Corrected source passes
1,105 engine CPU tests, including 28 settlement cases and full reproduction of 29 patches / 56 files.
The new native sampling dependency is explicitly hashed. No v0.28 GPU result or capability promotion
is claimed; the earlier source checkpoint below is historical.

Latest source candidate: **v0.27 / patch 28**, the dedicated Stage0
[host-settlement operation](../docs/adr/0054-deferred-host-sample-settlement.md). It connects the private
frontend barrier, primitive native utility and owning worker; retains uncertain pending owners;
checks native host/private-RNG results; and leaves capture read-only. Uncertain settlement requires
process retirement and blocks capture, execute/sample, scheduler resume and close/reuse. This source
candidate is CPU-tested only. The earlier v0.26 paired H100 result does not qualify these changed
source hashes; candidate image and full qualification flags remain unset.

[ADR-027](../docs/adr/0027-experimental-engine-extension.md) authorizes local engine changes.
[ADR-028](../docs/adr/0028-engine-state-foundation.md) defines the current implementation boundary.
[Evidence and remaining work](../docs/verification/engine-state-foundation.md).
Milestone: [confirmed SHM cleanup](../docs/verification/confirmed-shm-cleanup.md),
[ADR-029](../docs/adr/0029-confirmed-shm-cleanup.md) and the
[Wave-2 closeout checklist](../docs/verification/wave2-closeout-checklist.md).
The fourth patch adds [scheduler ownership and finished-state settlement](../docs/verification/scheduler-ownership.md).
The fifth adds [confirmed chunk-receiver drain](../docs/verification/receiver-drain.md).
The sixth adds [worker receive generation fencing](../docs/verification/worker-receive-generation.md).
The seventh adds [worker payload-loop idle observation](../docs/verification/worker-payload-idle.md).
The eighth adds [worker async-output ownership](../docs/verification/async-output-ownership.md).
The ninth adds [idle worker feedback retirement](../docs/verification/idle-worker-feedback.md).
The tenth adds [disabled native-KV observation](../docs/verification/disabled-native-kv.md).
The eleventh adds [connector-local SHM mapping ownership](../docs/verification/local-shm-mappings.md).
The twelfth adds [scheduler chunk-transport idle observation](../docs/verification/chunk-transport-idle.md).
The thirteenth adds [idle vocoder reference retirement](../docs/verification/vocoder-reference-retirement.md).
The fourteenth adds [private Whole-Euler graph retirement](../docs/verification/private-codec-graph-retirement.md).
The fifteenth adds [private HiFT and CFM-step graph retirement](../docs/verification/auxiliary-codec-graph-retirement.md).
The sixteenth adds [terminal private Flow encoder graph retirement](../docs/verification/encoder-graph-retirement.md).
The seventeenth adds [idle built-in sampling cache retirement](../docs/verification/idle-sampling-processors.md).
The eighteenth adds [opt-in local output-prefix drain](../docs/verification/local-output-prefix.md).
The nineteenth adds [opt-in local execution-Future ownership](../docs/verification/execution-future-ownership.md).
Patch 26 corrects the [initialized-context idle-barrier guard](../docs/adr/0052-initialized-context-idle-barrier.md)
after the real H100 checkpoint exposed a sticky policy latch being mistaken for active work.
It preserves the instructions policy and the other busy-owner guards. The v0.25 H100 retest acknowledged
native keep-pause after cancellation; retained-state capture/continuation still needs hardware proof.
Patch 27 implements [bounded scalar diagnostic metadata](../docs/adr/0053-bounded-scalar-inventory.md)
after the real owned-turn inventory exceeded its limit. v0.26 passes live owned-state inventory and
native keep-pause, but component capture refuses deferred host-sample work. The next selected-path
provider is [explicit native settlement](../docs/verification/deferred-host-sample-settlement.md),
including failure/uncertainty receipts and guarded resume. It is not implemented or GPU-qualified.

Upstream source stays in a separate checkout. The platform image pin is unchanged; no candidate image
has been built and no GPU capability is qualified. Apply the **whole ordered patch series**. Patch 1
alone predates the independent worker/transfer verification requirement and is not a supported candidate.

## What the source implements

1. `0001-explicit-resource-release.patch` introduces a conservative terminal resource signal.
2. `0002-state-inventory-and-resident-barrier.patch` adds bounded model/worker diagnostics, a private
   native barrier-status query and an idle-turn pause/resume coordinator for one dedicated local engine.
   It also strengthens cleanup across explicit close, started-open rollback and request-triggered
   cleanup: runner teardown, independent worker/transfer absence and any stage reopen must succeed
   before native admission is released. Retained pending operations survive local reaper retries.
3. `0003-confirmed-shm-cleanup.patch` preserves tracking on partial writes and cleanup failures,
   and adds a bounded sender-thread completion marker through the existing native utility channel.
   Explicit ID binding avoids verifying an empty prefix after scheduler mapping cleanup. Its ACK covers
   tracked SHM names/lockfiles only; mapped-reader and worker absence flags remain false.
4. `0004-scheduler-ownership-and-finished-state.patch` adds a bounded scheduler/KV census to paused
   native inspection, including deferred frees. It also settles already-finished Talker state after
   scheduler/worker/device fences, without a new forward or fabricated finish notification. The result
   is not a complete release verifier. Other model roles remain explicitly unsupported for settlement.
5. `0005-confirmed-receiver-drain.patch` waits on the actual chunk-adapter receiver thread after
   earlier polls return, fences new registration through acknowledgement publication, rejects unknown
   or remaining state and bounds cancelled markers. This is not a whole-worker transfer absence proof.
6. `0006-worker-receive-generation-fence.patch` captures a process-local receive registration identity
   before worker connector I/O and checks it before cursor/payload commit. Cancellation, replacement
   and same-object reuse cannot publish an obsolete read into the new registration. This does not
   prove worker thread drain, wire replay safety or complete checkpoint support.
7. `0007-worker-payload-idle-observation.patch` fences complete worker receive/send iteration frames
   and observes their declared maps from an idle paused local stage. Active I/O/callbacks, unknown
   layouts and remaining state refuse immediately. This is an instant partial observation; async
   model outputs, transfer-manager internals and complete resource absence remain unverified.
8. `0008-worker-async-output-ownership.patch` reserves bounded ownership before worker execute/sample
   calls and settles asynchronous results only after successful original get_output consumption.
   Native idle observation refuses pending/failed/abandoned work. This does not prove executor result,
   batch/device or whole-session absence; uncertain outcomes have no automatic reset/reap path.
9. `0009-idle-worker-feedback-retirement.patch` retires selected last-step references after verified
   batch removal/updates, output/payload idleness and a device fence, with ownership rechecks. It also
   recognizes constructor-disabled payload runtimes without accepting missing required state. Shared
   buffers, processor-private state, transfer managers and whole-session absence remain unverified.
10. `0010-disabled-native-kv-observation.patch` observes the typed disabled-manager/no-manager cases
    using declared/effective settings, local topology, runtime owners and callback/runner bindings.
    Startup routing metadata is permitted without opening a lazy connector. Enabled transfer/prefetch
    modes refuse; this does not verify payload connector internals or whole-session resource absence.
11. `0011-local-shm-mapping-ownership.patch` records each SHM open through construction and confirmed
    close, independently of names. Partial/uncertain outcomes remain owned; only known exported-view
    failures permit explicit close retry. Paused native/worker controls observe local retirement under
    existing payload/output fences. Peer readers, decoded payloads, other connector instances and
    complete absence remain separate; native admission stays blocked.
12. `0012-chunk-transport-idle-observation.patch` retires adapter receive/send frames before idle waits
    and avoids retaining failed requests through traceback-bearing log arguments. A native control
    observes known adapter data, queues, failures, confirmations, tracked-name ledger and local mappings
    under both loop fences, with scheduler identity/ownership rechecks. Callback-private state, other
    process owners and whole-session absence remain unverified; no admission release is enabled.
13. `0013-idle-vocoder-reference-retirement.patch` adds explicit retirement of tracked runtime
    reference WAV files and declared backend feature/setup cache entries at an idle Code2Wav boundary.
    Typed/bounded metadata, owned paths, empty request/prefetch state and worker/native fences are
    required; uncertainty retains tracking and unknown files refuse without wildcard deletion.
    Normal caching is unchanged. Shared codec/graph aliases and whole-session absence remain unverified.
14. `0014-private-whole-euler-graph-retirement.patch` adds opt-in separate private pool/stream
    lifetimes for arena and slot graph groups. Explicit idle retirement requires returned resident
    slots and resets the whole wrapper's graphs before dropping static owners. Uncertain private
    teardown blocks capture/replay/retry until stage reconciliation. CUDA capture/reset remains
    untested; the flag defaults off. Other codec owners and whole-session release remain unverified.

15. `0015-private-hift-and-cfm-graph-retirement.patch` tracks private HiFT/CFM-step generations from
    active warmup through capture and confirmed reset. Idle retirement requires complete graph/static
    tables and stable bindings; uncertain outcomes block reuse. The existing native/worker utility
    accepts an optional pair retirement request and validates scoped receipts. The Whole-Euler private
    path also warms on its eventual capture stream. Defaults stay off; encoder/allocator/session
    absence remains unverified and actual CUDA behavior is untested. The full CPU suite passes 627 checks.

16. `0016-terminal-encoder-graph-retirement.patch` tracks shared/exact/sentinel encoder graph captures
    and declared static resources, retaining uncertain owners. An optional native/worker control
    deduplicates encoder aliases and resets every graph before clearing static owners. The wrapper is
    terminal after close: rebuild the stage before further serving. Defaults stay off; NPU/ROCm,
    stream destruction, allocator/session absence and real CUDA behavior remain unverified.
    The full CPU suite passes 672 checks; 44 file hashes and all 16 patches reproduce.

17. `0017-idle-builtin-sampling-retirement.patch` validates reviewed built-in processor request/cache
    owners, their batch metadata aliases and the existing worker/native idle fences. It retires only
    declared cache references, keeps fixed buffers/constants, permits later ordinary updates and
    poisons uncertain outcomes. Unknown/custom state refuses. The full CPU suite passes 712 checks;
    45 file hashes and all 17 patches reproduce. Fixed buffers, external/executor/output owners and
    whole-session absence remain unverified; no admission or checkpoint capability is enabled.

18. `0018-local-output-prefix-drain.patch` adds an off-by-default output-thread implementation with
    per-frame ownership, bounded outstanding sends/markers and Future-based FIFO prefix confirmation.
    The last payload frame returns before another queue wait; confirmation waits for all prior local
    trackers and clears retained serialization buffers. Unknown send failure retains owners and
    signals core failure. Queue tails, peer/heard delivery, executor Future owners and whole-session
    absence remain unverified. The full CPU suite passes 733 checks, including real local ZeroMQ;
    46 file hashes and all 18 patches reproduce. No complete release or checkpoint capability is enabled.

19. `0019-local-execution-future-ownership.patch` registers local execute/sample calls before launch,
    retaining metadata until normal Future completion and actual Future-object retirement. It keeps
    original result/cancellation/timeout interfaces and phase-lock behavior. Retained, cancelled, failed
    or abandoned Futures block observation; weakref callbacks use a reentrant metadata lock. Native
    controls require empty bounded batch queues and fence new tracked calls. Defaults stay off;
    external results, callback-private state and complete absence remain unverified. The full CPU
    suite passes 763 checks; 48 file hashes and all 19 patches reproduce.

20. `0020-stage0-component-state-codec.patch` adds typed bounded actual Stage0/component bytes and a
    detached CPU restore. It preserves context/window/prepared state, binds pinned processor source and
    configuration, and captures committed explicit audio KV rows. Unknown state, opaque caches, distinct
    storage views and CUDA tensors refuse. It does not install sessions or enable complete checkpoint
    recovery. [ADR-046](../docs/adr/0046-stage0-component-state-codec.md) and
    [CPU evidence](../docs/verification/stage0-component-state-codec.md): 16 focused checks; 784 full CPU
    checks including profile verification. All 20 patches/49 files reproduce; 45 Python files compile/lint.

21. `0021-private-stage0-worker-capture.patch` connects paused native utility dispatch and the worker
    owner thread to the CPU Stage0 codec, preserving resident requests/slots/KV. It checks selected
    configuration and ownership before/after the device-fence callback and encoding, and bounds private
    results without promoting recovery/activation claims. [ADR-047](../docs/adr/0047-private-stage0-worker-capture.md)
    and [CPU evidence](../docs/verification/stage0-worker-capture.md): 31 focused / 815 full CPU checks,
    21 patches/50 files reproduced; 46 Python sources compile/lint. Frontend-authorized publication,
    actual CUDA copies and worker restore/activation remain absent.

22. `0022-full-attention-kv-component.patch` adds scheduler-planned committed KV capture using native
    page views and a detached CPU logical-page decoder. It handles the authoritative scheduler frontier
    without assuming the worker's cached counter is current. An explicit blocking host-copy provider
    is also added to Stage0; CUDA behavior remains unqualified. [ADR-048](../docs/adr/0048-full-attention-kv-component.md)
    and [evidence](../docs/verification/ar-kv-component.md): 893 full CPU checks, 22 patches/51 files
    reproduced, 47 Python sources compile/lint. Native target allocator/request/RNG restore, device
    restore, other-stage providers and coordinated activation remain missing.

23. `0023-native-kv-target-reservation.patch` adds an isolated native KV target transaction using the
    real no-prefix FullAttention allocator. It copies to fresh physical pages, verifies readback before
    acknowledging worker-zeroing markers, and supports verified zero/native free discard. Uncertain
    outcomes retain reservations. [ADR-049](../docs/adr/0049-native-kv-target-reservation.md) and
    [CPU evidence](../docs/verification/native-kv-target.md): 32 focused / 925 full checks, 23 patches/
    52 files reproduced, 48 Python sources compile/lint; Omni ledger 83 owners/902 fields. Native request
    metadata/RNG reconstruction, worker registration/control wiring, other stages and activation remain
    missing. CUDA copy code is authored but unqualified; the target never becomes admission eligible.

24. `0024-native-request-state-component.patch` adds private paused native/worker AR metadata capture,
    strict bounded portable bytes, detached native Request/CachedRequestState construction and advanced
    private RNG restoration. Process RNG is staged, not installed. Request/KV identity/frontiers are
    cross-checked before reservation; actual WorkerWrapperBase binding corrects the earlier direct-handle
    fixture/guard mismatch. [ADR-050](../docs/adr/0050-native-ar-request-state.md) and
    [evidence](../docs/verification/native-ar-request-state.md): 88 request / 36 native target focused
    cases; 1,017 full CPU checks, 24 patches/53 files reproduced, 49 Python sources compile/lint. Ledgers:
    Omni 83/903, vLLM 22/348. Worker registration, waiting-state/scheduler handoff, process RNG application,
    audio-stage/device apply, all-stage activation and GPU qualification remain open.

25. `0025-quarantined-ar-installation.patch` adds parked native AR registration with exact queue/count/
    worker ownership, original-component verification of mutable staged metadata and explicit KV handoff.
    Confirmed detach precedes native zero/free; uncertainty retains quarantine/capacity. The native
    next-input path rebuilds actual batch/page-table/sampling state while retaining the advanced private
    generator. [ADR-051](../docs/adr/0051-quarantined-ar-installation.md) and
    [evidence](../docs/verification/quarantined-ar-installation.md): 40 installation / 164 affected /
    1,057 full CPU checks, 25 patches/54 files reproduced, 50 Python sources compile/lint. Ledgers:
    Omni 84/915, vLLM 22/348. Mixed-mask installation refuses; native/public restore wiring, model/audio/
    device apply, process RNG, all-stage activation, cleanup/probes/image and GPU remain open.

**The independent absence verifier is still unimplemented and defaults to false.** Logical cleanup
queues transfer reclamation; it cannot prove reclamation completed. The candidate therefore retains
native capacity after execution instead of manufacturing a positive release signal. It is not ready
for a paid qualification run or production deployment.

Inventory hooks observe MiniCPM-o Stage0, Talker and Code2Wav owners plus selected worker requests,
intermediate payloads and batch RNG ownership. Metadata includes storage capacity and aliases, never
user values, tensor contents, RNG seeds or device addresses. Reports are bounded and identify missing
owners. Storage references are not allocator reservations; model and worker subtotals may overlap.

The resident barrier refuses active input/output, VAD, tool work and shared/distributed deployments.
It uses cache-preserving stage pause ACKs only on one frontend, one session, local single replicas,
TP1/PP1/DP1. Timeout or cancellation leaves the input gate held until an exact matching resume or
verified close. Late model output fences the session. This is not streaming pause or a checkpoint.
Native attachment generation and local model-output counters are not platform lease epochs or wire
journal sequence numbers. Authenticated platform integration remains unfinished; public client events
and the normal sidecar's unsupported state capabilities are unchanged.

`state-owners.json` records reviewed fields and unresolved dependencies. The offline drift check rejects
changed source, undeclared fields and incorrect revisions. Passing it does not prove exhaustive coverage.
`vllm-state-owners.json` checks the pinned dependency's scheduler/allocator/batch declarations separately;
the full CPU target runs both ledgers. Neither ledger attests the dependencies inside a running image.

## Reproduce on CPU

Use separate checkouts of the public upstreams at these exact commits:

- vLLM-Omni: `5917730a4b02aedb44d374173cdc1b10484ccd52`.
- vLLM dependency source: `5df63a7203cdb9328d824a27b682e77c7b9928be`.

The dependency checkout is source-review evidence, not attestation of the wheel in an image. Use a
supported Python 3.11–3.13 environment; the recorded environment is Python 3.12.6. Install the direct
CPU test pins in `infra/engine/cpu-requirements.txt`. No vLLM/CUDA runtime or model weights are required.
The local transport checks use PyZMQ 27.2.0/libzmq 4.3.5; the CPU target checks both versions.

From this platform repository:

```sh
python3 tools/prepare_engine_checkout.py --source /absolute/path/to/vllm-omni \
  --vllm-source /absolute/path/to/vllm --apply
make test-engine-state SEMA_ENGINE_SOURCE=/absolute/path/to/vllm-omni \
  SEMA_VLLM_SOURCE=/absolute/path/to/vllm \
  SEMA_ENGINE_PYTHON=/absolute/path/to/cpu-env/bin/python \
  SEMA_PROCESSOR_SOURCE=/absolute/path/to/processing_minicpmo.py
```

Preparation checks base/patch/file fingerprints, refuses unrelated changes and validates the entire
series in a scratch tree before applying it to a clean checkout. Omitting `--apply` verifies an existing
candidate. The Make target checks dependency source and CPU runtime versions, owner drift, byte-for-byte
patch replay and actual selected source methods/classes with collaborator isolation and real CPU tensors.
It neither builds an image nor contacts a cloud service. These tests do not run the full upstream
runtime or prove CUDA behavior, model quality, full state recovery or safe capacity reuse on hardware.
The processor test input must match the exact public model revision/source SHA-256 recorded in
`state-owners.json:model_processor_source_review`; the full target requires its path. Its actual classes
and snapshot/STFT methods run with inherited call plumbing isolated and test filter coefficients,
not the full Transformers/model package. See the component evidence for that boundary.
The cleanup checks use real local ZeroMQ, tiny POSIX shared-memory segments and real threads. A restricted local
environment may need permission for those OS resources; this is CPU testing and does not use a GPU.

Temporary review checkouts are disposable. Durable patches, manifests, the owner ledger and tests are
stored here so another agent can reproduce the work without those directories surviving.
