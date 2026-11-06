# Implementation and evidence snapshot

**Latest completed result, 2026-11-06:** [paired H100 resident comparison](../verification/final-resident-comparison-20261106.md)
**passed**, after the actual-image CPU native serialized-playback canary passed. Each separate engine
arm produced 151,680 follow-up audio bytes, a naturally completed new response and confirmed 3,160ms
simulated playback. Native input advanced 8→15; accepted output advanced 36→51 in control and 35→50
after keep-pause/resume, with stable native identity/lease/turn epoch. Both process groups stopped,
memory returned to 4 MiB and both containers terminated. **147 validation tests** and lint/format/diff
checks pass. The one-claim CPU240/GPU600 guard retains earlier failed envelopes; reservations total
**$54.876661** against **$54.893328**, not verified billing. No more GPU attempt is admitted by this
continuation. Native release remains unverified (the nested broad probe retains its close failure).
Full checkpoint recovery, concurrency and Wave-2 closeout remain open. The next selected-path
provider is [deferred host-sample settlement](../verification/deferred-host-sample-settlement.md).
This supersedes the earlier pending-run statements below.

**Latest execution checkpoint, 2026-11-06:** [handoff and next steps](HANDOFF_2026-11-06_POST_RESUME.md).
The latest H100 unpaused control produced fresh completed audio but failed because the probe missed
the native playback-ack wrapper; no pause/resume treatment ran. The actual serializer regression now
passes after a local probe fix; **129 local validation tests**, lint, format and diff checks pass.
The corrected exact-image CPU canary and final GPU comparison are pending. All completed containers
terminated. Reserved compute is $54.776661 against a $54.893328 ceiling, not verified billed spend.
No productive post-resume or full Wave-2 qualification pass is claimed. This supersedes conflicting
older same-date execution summaries below.

As of **2026-11-06**. This snapshot separates product ambition from qualification. Consult
[TASKS](../../TASKS.md) and newer specific verification artifacts before continuing work. This corpus
ingestion did not rerun engineering tests or allocate compute; test counts below are recorded evidence.

Latest post-resume diagnosis, 2026-11-06: [confirmation method and current gate](../verification/post-resume-confirmation.md).
The probe now separates delivery from simulated playback confirmations, requires a completed fresh
audio response and compares live native progress rather than the archived pause frontier. A paired
unpaused-control/resident-treatment driver is prepared, using fresh engine processes in one bounded
allocation and stopping after a failed or unclean first arm. **111 local harness checks** pass.
Neither a continuation fix nor a GPU pass is claimed. An exact-image CPU-only canary passed source,
HTTP/native-error and harness imports, then timed out at 30 seconds importing the whole orchestrator;
its container terminated and no GPU was allocated. Trace capture for a subsequent CPU diagnosis is
prepared but not retested on cloud. The paired GPU run stays gated until this CPU import check passes.
The prior H100 post-resume timeout's cause remains unresolved; playback omission is a test gap, not a
proven cause. No production engine or capability flag changed. The $0.01 CPU reservation brings
cumulative envelopes to $51.643328; billing is unverified. No new GPU run or retry occurred.

Latest user-directed cheap-GPU → H100 sequence, 2026-11-06:
[scope and evidence](../verification/cheap-gpu-and-resident-baseline-20261106.md). The A10 component
gate passed native KV codec/device-copy/attention continuation across four synthetic layouts, real
pinned CUDA copies/events and private Philox rewind. It does not establish native target activation or
model recovery. The source-matched H100 resident baseline started MiniCPM-o 4.5 in 221.255s, passed
real audio/history/reconnect/stale-generation checks, fresh completed turns, all-stage inventories,
keep-pause and resume ACK. **Its post-resume turn timed out; new model audio after resume is unproved.**
The baseline is **fail**; capture was explicitly not exercised, not waived into a checkpoint success.
All containers terminated, engine memory returned to 4 MiB, and a service listing showed no active
validation containers. Native release remains unverified. Local failed-turn diagnostics now retain
input/wait/response progress; **86 harness checks** pass, with no GPU retest or continuation-fix claim.
No engine capability flag or image was promoted. The next bounded task is local continuation diagnosis
and then a controlled unpaused-versus-paused model comparison if needed; the settlement provider
remains missing. The announced $3 sequence has used both one-attempt limits; envelopes total
$2.983333 for this sequence / $51.633328 cumulative. Actual billing is unverified; no GPU retry started.

Latest validation workflow, 2026-11-06: the user requested earlier local checks and cheaper device
tests. The [validation ladder](../verification/validation-ladder.md) now separates local CPU logic,
installed Linux runtime integration, weights-free CUDA components and full-model qualification.
The M2 Pro development machine has a Metal GPU and working Docker, but no NVIDIA CUDA execution
through that GPU. A local pinned amd64 Docker CPU recipe is prepared and shell-checked; its large
image was not pulled or built. The [cheap component attempt](../verification/cuda-components-20261106.json)
passed whole installed native imports and MessagePack/wrapper RPC on Modal CPU in 15.494 seconds.
The L4 was not scheduled and was cancelled before execution; all validation containers terminated.
No CUDA component pass is claimed. The launcher now has a separate placement deadline and queued
container cleanup; **77 local harness checks** and five deferred-commit diagnostics pass. Its updated
placement guard has not been retested on cloud. The full $0.10 reservation is retained: cumulative
envelopes are **$48.649995**, not verified billed spend. No retry or H100 was launched. Full Wave 2
and the selected deferred host-sample settlement provider remain incomplete. Do not repeat the known
full-model capture failure until the provider is implemented and the cheaper gates pass.

Current user-directed checkpoint, 2026-11-06: run hardware validation of the implemented candidate
before continuing the missing state providers. The [checkpoint record](../verification/wave2-current-candidate-checkpoint.md)
and [1,057-case inventory](../verification/wave2-checkpoint-test-map-20261106.json) distinguish CPU
passes, related hardware scenarios and untested device paths. All 1,057 engine CPU cases, 64 adapter/
runner/benchmark cases, uncached Go race tests with disposable PostgreSQL/S3/KMS, the separate-process
control-plane/agent test, 59 validation checks, Ruff and Go vet pass. The first bounded H100 job passed
CPU source/decoder attestation but failed before model startup on a new harness import-path bug;
both containers terminated. That bug now has a fresh-process CPU regression check. A corrected
[explicitly approved checkpoint](../verification/gpu-checkpoint-20261106b.json) started the patched
MiniCPM server on H100 in 298.374 seconds, produced real audio, reconnected the same native session,
verified the public heard-prefix and late-ACK history behavior, and passed a running native-state query.
It then stopped on a second test-bridge bug: expected native rejections raise an exception, and the
bridge incorrectly exposed HTTP500. Pause/capture/post-resume were not reached. The bridge correction
and positive-generation test now pass local checks plus a real CPU-only Modal HTTP/native-exception
canary; they remain untested against the GPU controls. All test containers terminated. Sparse GPU
samples peaked at 58,490 MiB, not a measured admission profile. Overall GPU checkpoint status stays
fail; private heard-context, native release, recovery and full Wave-2 qualification remain unproved.
No further GPU retry started. A separate two-session, then measured four-session checkpoint is planned
at the user's request; shared-engine recovery remains unsupported. Full-seal gates remain unchanged.

Latest follow-up, 2026-11-06: the [approved remaining-control H100 attempt](../verification/gpu-checkpoint-20261106c.json)
started v0.24 in 244.306 seconds, emitted 134,400 audio bytes, passed same-session reconnect/public
heard-history/late-ACK checks, native running query and positive stale-generation rejection. Pause
refused `session_policy_owners_not_idle`; capture/continuation were not reached. All containers
terminated and GPU usage returned to its 4-MiB pre-load observation. Native per-session release
remained unverified. Source diagnosis found a definite guard bug: the sticky context-initialized
instructions latch was mistaken for active work. [ADR-052](../adr/0052-initialized-context-idle-barrier.md)
and patch 26 preserve that policy/latch and all active-work guards while correcting idle eligibility.
The actual pinned append→barrier regression fails before and passes after the correction. **1,059
full engine CPU checks** pass in 92.16 seconds, 41 focused checks and 59 validation checks pass, and
all 26 patches/54 files reproduce; owner counts remain Omni 84/915 and vLLM 22/348. Source is now
experimental v0.25, with a refreshed profile provenance lock and no deployment-policy/capability change.
[The v0.25 case inventory](../verification/wave2-checkpoint-test-map-v025-20261106.json) explicitly
marks hardware untested; old GPU results remain v0.24 evidence. No further GPU attempt started.
Reservations total $37.216663 against $37.30 approved, not verified billed spend. Retest the corrected
single-session controls before concurrent-session hardware work. Full recovery, cleanup/private-context/
resource proof and the continuous hour remain pending; Wave 2 is not closed.

Subsequent v0.25 hardware update: [the approved retest](../verification/gpu-checkpoint-20261106d.json)
started in 223.253 seconds, generated real audio, passed reconnect/public history/late-ACK/native query/
positive stale-generation checks, and obtained keep-pause ACKs from all three stages. The corrected
context latch no longer blocks pause. Inventory then refused because the prior history test cancelled
its response and retired its stage owners; the paused current-epoch input sequence was zero. This is
an empty/post-cancel pause, **not retained-state capture or continuation proof**. The harness now creates
another explicit naturally completed turn in the same session, verifies live owners before pausing,
requires a positive input frontier and excludes old queued audio from post-resume progress evidence.
**66 validation checks pass**; engine source/policy/capabilities are unchanged and its recorded full CPU
result remains 1,059. The revised workload is not GPU-tested. Engine/container teardown completed and
GPU usage returned to its 4-MiB starting observation; native per-session release remains unverified.
Reservations total $40.049996 against $40.05 approved, not actual billed spend. No further GPU attempt
started. Retained-state continuation, multiple sessions, full recovery/cleanup/private-context/memory
proof and the continuous hour remain pending; Wave 2 remains open.

Latest autonomous continuation, 2026-11-06: the user authorized fixes and GPU tests without further
routine confirmation. The agent bounded this continuation to $9 additional reserved compute and three
H100 attempts. [Attempt e](../verification/gpu-checkpoint-20261106e.json) proved a fresh naturally
completed input turn, then hit a real worker inventory metadata overflow. Patch 27 / experimental
v0.26 compacts only immutable scalar sequence metadata and adds a finite cumulative scan budget;
[ADR-053](../adr/0053-bounded-scalar-inventory.md) records the limits. **1,072 full engine CPU checks**
pass in 92.87 seconds; all 27 patches/54 files reproduce and causal owner counts remain 84/915 and
22/348. No deployment policy or full capability flag changed.

[Attempt f](../verification/gpu-checkpoint-20261106f.json) passed live inventories for all three
stages and native pause with positive input frontier, then exposed a validation-only callable RPC
serialization error. The harness now uses a fixed named worker method with primitive arguments,
separately hashed instrumentation and a real native codec/worker-wrapper CPU canary. It leaves
`VLLM_ALLOW_INSECURE_SERIALIZATION` disabled. **70 validation-harness checks** pass.

[Attempt g](../verification/gpu-checkpoint-20261106g.json) passed that canary and reached the real
native → worker capture route. Fresh input/audio, same-session reconnect, public heard-history,
positive-generation refusal, all-stage worker/scheduler inventories and owned-state keep-pause passed.
Capture safely refused `stage0_capture_model_work_pending`. Live inventory contains a native pending
sample with a CUDA event and deferred host bookkeeping. Device pause alone does not apply that host
commit. [The next settlement workplan](../verification/deferred-host-sample-settlement.md) requires
explicit owner-thread settlement, retained/poisoned uncertainty and guarded resume; this provider is
not implemented. Five additional focused CPU diagnostics execute the actual native host-commit method
and cover event/update ordering, private RNG rewind, binding restoration, one-time application,
nonintersecting sessions and event-failure ambiguity. They are not another full-suite or GPU proof.

All three continuation attempts terminated their engines and containers, returning observed GPU
usage to the 4-MiB starting level. This continuation reserved $8.499999 of its $9 cap; cumulative
reservations are $48.549995 against $49.05, not verified billed spend. The three-run cap is reached;
no further GPU allocation started. [The v0.26 case map](../verification/wave2-checkpoint-test-map-v026-20261106.json)
preserves individual CPU evidence and narrow GPU scenario coverage. No component bytes were exported,
and resident post-resume continuation, multi-session hardware, full restore/release/private-context/
memory proof and the continuous hour remain open. **Wave 2 is not closed.**

Research update, 2026-11-05: the fourth, 19-page [adapter strategy report](ADAPTER_STRATEGY.md) is
preserved and assessed against current code. Execution-class boundaries fit the intended vision;
broad class support/reuse remain unproved. This documentation update reran no engineering tests,
changes no capability flags, roadmap order or Wave-2 gates, and authorizes no compute.

Current execution priority: [Wave-2 scope control](../verification/wave2-scope-control.md). The
[one-session V1 development profile](../../infra/engine/qualification/README.md) is now frozen with
reproducible upstream YAML inheritance and a provenance lock. Five focused CPU profile checks pass;
native typed configuration and runtime/image attestation remain unvalidated. The
[actual state-provider map](../verification/wave2-state-provider-map.md) identifies missing typed
export/import and coordinated activation, rather than another optional cleanup prerequisite. The first
CPU Thinker component is now implemented below; establish surviving per-stage KV/codec/RNG state at
the declared idle-turn boundary and compose the all-stage path. No complete all-stage round trip exists.
Full-run acceptance remains unchanged; optional mode support is deferred.

Latest parked installation: [ADR-051](../adr/0051-quarantined-ar-installation.md) and
[AR installation evidence](../verification/quarantined-ar-installation.md). Patch 25 installs actual
native request/cache owners and blocked/holding queues with the correct waiting-input count, keeping
PAUSED_ALL, quarantine and an empty runnable batch. Staged metadata is rechecked against its original
component commitment; verified detach precedes native zero/free, while ambiguity retains reservations.
The actual Omni/native next-input update, extra KV allocation, worker update and InputBatch/page-table/
sampling builders prepare the append without reseeding the private generator. **1,057 full CPU checks**
pass, including 40 new installation cases; 164 affected checks pass. All 25 patches/54 files reproduce;
50 Python sources compile/lint. Ledgers check Omni 84/915 and vLLM 22/348. Native startup, authority,
device synchronization and model execution remain isolated/unqualified. Mixed-prompt-mask installation
explicitly refuses because the pinned streaming updater does not replace that mask. Native/public
restore wiring, Thinker/audio-stage/device apply, process RNG application and all-stage activation/
continuation, cleanup/context/resource probes and exact image/hardware qualification remain open.
Full Wave-2 GPU testing is not ready; this is not the last prerequisite or a near-complete ETA.
No GPU/cloud/image/upload/spend or new reservation occurred.

Earlier request integration: [ADR-050](../adr/0050-native-ar-request-state.md) and
[native AR request evidence](../verification/native-ar-request-state.md). Patch 24 connects private
paused native → local UniProc → worker request metadata capture, reconstructs detached native Request/
CachedRequestState and advanced private RNG, stages process RNG without applying it, and cross-checks
request/KV identity/frontier before native reservation. It also corrects the KV target's real native
WorkerWrapperBase binding, which the earlier direct-worker fixture missed. **1,017 full CPU checks pass**,
including 88 focused request cases and 36 updated KV target cases. All 24 patches/53 files reproduce;
49 Python sources compile/lint. Ledgers check Omni 83/903 and vLLM 22/348. Complete native startup,
pause/authority/device fences and model inference remain untested. Worker/InputBatch registration,
waiting queues/counters, global RNG application, Thinker device apply, audio-stage providers, all-stage
activation/continuation and integrated cleanup/context/memory/image/GPU gates remain open. No full
Wave-2 run is ready. Continue that selected path; source/test counts do not justify a near-complete ETA.
No GPU/cloud/image/upload/spend or new reservation occurred.

Earlier target component: [ADR-049](../adr/0049-native-kv-target-reservation.md) and
[native KV target evidence](../verification/native-kv-target.md). Patch 23 uses real native allocator
reservations, copies decoded KV into fresh target pages, verifies readback before consuming pending
worker-zeroing markers, and supports verified zero/free discard. Failures retain uncertain reservations.
**925 full CPU checks pass**, including 32 focused target cases; 23 patches/52 files reproduce and
48 Python sources compile/lint. Omni ledger is 83 owners/902 fields; vLLM remains 21/305. Runtime
startup, pause/authority/device fences and sampling setup are isolated in these tests. This helper
requires a caller-supplied native Request; it does not reconstruct metadata/RNG, register worker state,
wire a native restore API or activate any stage. Complete request/input/position/RNG reconstruction,
other-stage/device apply and coordinated continuation remain the next work. Full GPU qualification is
still blocked; plan for multiple focused engineering days, potentially longer until that path works.
No GPU/cloud/image/upload/spend or new reservation occurred.

Earlier state data: [ADR-048](../adr/0048-full-attention-kv-component.md) and
[AR KV / host-copy evidence](../verification/ar-kv-component.md). A twenty-second source patch captures
committed full-attention KV rows through the private native/worker route and reconstructs detached CPU
logical pages. Native view/stride/backing and page ownership are validated. The scheduler token frontier
is authoritative because worker cached counts can lag a completed step. CPU attention continuation
matches after logical-page reconstruction; uncommitted/unrelated rows are excluded. Stage0 has explicit
blocking host-copy support, with CUDA code authored but untested on hardware. **893 full CPU checks**
pass; 22 patches/51 files reproduce and 47 Python sources compile/lint. Ledger counts remain 82/883
and 21/305. Native allocator/request/RNG/device restore, audio-stage providers, authority/frontier/
storage composition, activation, probes/cleanup/image and hardware qualification remain open. No GPU,
image build, source upload or new compute reservation occurred. Plan for multiple focused engineering
days, potentially longer; narrow that only after a complete all-stage restore/continuation works.

Earlier capture integration: [ADR-047](../adr/0047-private-stage0-worker-capture.md) and
[native/worker CPU evidence](../verification/stage0-worker-capture.md). A twenty-first source patch
connects private native capture → local UniProc RPC → worker owner thread → actual CPU Stage0 codec.
Selected resident request/slot/KV maps remain intact. Loaded pin/config/audio dimensions, completed
work and owner/input identities are checked before/after capture; unknown or changed state refuses.
31 focused / 815 full CPU checks pass; 21 patches/50 files reproduce and 46 Python sources compile/
lint. Native pause, synchronization and loaded config are test collaborators; no running engine/image
was exercised. Frontend lease/barrier/frontier publication, CUDA copies, other-stage/AR KV providers,
worker restore and coordinated activation remain missing. No full Wave-2 GPU attempt is ready or newly
authorized, and no GPU/cloud/image/upload/spend occurred. Continue the state-lifecycle path.

Earlier state implementation: [ADR-046](../adr/0046-stage0-component-state-codec.md) and
[Stage0 component evidence](../verification/stage0-component-state-codec.md). A twentieth source patch
adds bounded typed export and detached CPU restore of actual Thinker/window/prepared state, the pinned
mel snapshot/configuration and committed **audio-encoder** KV rows. It does not capture the AR LLM's
paged KV or all other stages. Sixteen focused checks pass, including native window/frontend continuation
and corruption/binding refusal; the full CPU target passes 784 checks including the five profile checks.
All 20 patches/49 files reproduce, 45 Python files compile/lint; owner ledgers remain 82/883 and 21/305.
CUDA tensors, opaque caches, distinct aliased views and unknown dynamic state refuse. Native worker
capture/apply, other-stage/KV/RNG providers, coherent delivery/heard state and activation remain open.
No complete state round trip, image/GPU qualification or new paid/cloud action occurred. The normal
serving path and full capability flags are unchanged. Continue with actual selected-path survivors and
provider composition rather than optional cleanup expansion.

Latest executor ownership: [ADR-045](../adr/0045-local-execution-future-ownership.md) and
[CPU evidence](../verification/execution-future-ownership.md). A nineteenth patch adds off-by-default
local execute/sample Future registration before launch. Normal completion and actual object retirement
are both required; cancellation/failure/abandonment stays uncertain. Original Future interfaces and
phase locks are preserved. **763 CPU checks** pass, including actual pinned single-step/batch-queue
methods and GC reentry; all 19 patches replay and 48 file hashes match. Omni checks **82 owners /
883 fields**; vLLM stays **21 / 305**. External results/callback-private state, fixed buffers, queue
tails, remaining aliases and whole-session cleanup verification remain open. Complete state recovery
is still unimplemented and the largest qualification uncertainty. Integrated runtime/GPU remains
unpassed. No GPU, cloud action, image build, upload or new reservation occurred.

Earlier output ownership: [ADR-044](../adr/0044-local-output-prefix-drain.md) and
[CPU/local ZeroMQ evidence](../verification/local-output-prefix.md). An eighteenth patch adds an
off-by-default output-thread implementation and Future-based local prefix confirmation. Every client/
coordinator frame is tracked; payload frames return before the next wait, and a confirmed prefix drops
retained serialization buffers. Later queue messages, peer delivery and heard output remain outside
the receipt. **733 CPU checks** pass; all 18 patches replay and 46 candidate file hashes match. Omni
checks **79 owners / 874 fields**; vLLM stays **21 / 305**. Real local ZeroMQ and selected pinned
serializer code run on CPU; full runtime/GPU checks remain unrun. Executor Future/callback/result
owners, queue tails, fixed buffers, other aliases and whole-session verification remain open. Complete
state recovery remains unimplemented. No GPU, cloud, image build, upload or new reservation occurred.

Earlier sampling ownership: [ADR-043](../adr/0043-idle-builtin-sampling-retirement.md) and
[CPU evidence/composition handoff](../verification/idle-sampling-processors.md). A seventeenth patch
adds explicit retirement of declared idle built-in sampling cache references. It validates empty
request state and stable aliases, refuses unknown custom processors, and poisons uncertain outcomes.
Normal inference and fixed buffers are preserved. **712 CPU checks** pass; all 17 patches replay and
45 candidate file hashes match. Omni stays **75 owners / 854 fields**; vLLM now checks **21 / 305**.
Fixed batch/device buffers, executor Future/result/exception owners, output transport, other model/
callback/process aliases and global cleanup composition remain open. The independent whole-session
verifier still defaults false. Complete state export/import/activation and integrated runtime/GPU
qualification remain unimplemented/unpassed. No GPU, image, cloud action, upload or new reservation occurred.

Earlier graph ownership: [ADR-042](../adr/0042-terminal-private-encoder-graph-retirement.md) and
[CPU evidence](../verification/encoder-graph-retirement.md). A sixteenth patch adds opt-in terminal
retirement for Code2Wav encoder shared/exact/sentinel graphs. It retains partial capture owners,
deduplicates backend aliases and requires rebuilding a retired stage before serving again. **672 CPU
checks** pass; ledgers check Omni **75 owners / 854 fields** and vLLM **17 / 288**. All 16 patches
replay and 44 file hashes match. CUDA behavior remains untested and defaults stay off. Next is remaining
owner review, global cleanup composition and independent whole-session verification. Complete typed
state export/import/activation remains unimplemented and is the largest qualification uncertainty.
Integrated runtime/image, private heard-context/memory probes, faults and the hour remain open. No GPU,
image build, cloud action, upload or new reservation occurred.

Earlier graph ownership: [ADR-041](../adr/0041-private-hift-and-cfm-graph-retirement.md) and
[CPU evidence](../verification/auxiliary-codec-graph-retirement.md). A fifteenth patch adds opt-in
private HiFT/CFM-step graph generations and guarded retirement through model/worker/native controls.
Uninstalled graphs and uncertain warmup/capture/teardown block reuse. **627 CPU checks** pass;
ledgers check Omni **72 owners / 811 fields** and vLLM **17 / 288**. All 15 patches replay and
42 candidate file hashes match. CUDA behavior remains untested; flags remain off by default.
Encoder shared/exact/sentinel graph retirement is the next component, followed by global cleanup
composition and independent verification. Complete state recovery and integrated runtime/GPU
qualification remain open. No GPU, image, cloud action, upload or new reservation occurred.

Earlier graph ownership: [ADR-040](../adr/0040-private-whole-euler-graph-retirement.md) and
[CPU evidence](../verification/private-codec-graph-retirement.md). A fourteenth patch adds opt-in
private pools/streams for separate Whole-Euler arena/slot graph groups and guarded idle retirement.
Live resident handles refuse; uncertain private capture/sync/reset outcomes poison reuse until stage
reconciliation. **590 CPU checks** pass; ledgers check Omni **69 owners / 762 fields** and vLLM
**17 / 288**. CUDA capture/reset is isolated in the CPU tests and remains untested on hardware.
The flag remains off by default; no image enables it. HiFT/encoder/other codec owners, whole-session
verification, state recovery and integrated runtime/GPU qualification remain open. No GPU, image,
cloud action, source upload or new reservation occurred.

Earlier model cleanup: [ADR-039](../adr/0039-idle-vocoder-reference-retirement.md) and
[CPU evidence](../verification/vocoder-reference-retirement.md). A thirteenth patch adds guarded
retirement of idle runtime reference files and declared vocoder feature/setup cache entries. Normal
finish and warm-cache behavior remain unchanged; active, unknown or uncertain owners refuse. Private
worker/native controls require idle output/payload/device/scheduler checks and validate scoped ACKs.
**548 CPU checks** pass; source ledgers check Omni **65 owners / 698 fields** and vLLM **17 / 288**.
Shared codec/graph aliases, full model/session absence, checkpoint/restore and integrated runtime/GPU
qualification remain open. No GPU, image build, cloud action, source upload or new reservation occurred.

Earlier adapter ownership: [ADR-038](../adr/0038-chunk-transport-idle-observation.md) and
[CPU evidence](../verification/chunk-transport-idle.md). A twelfth patch retires scheduler transport
loop frames before idle waits and prevents buffered exception logs from retaining failed requests.
A paused native control checks known adapter data/queues/failures/confirmations, tracked-name ledger
and local mappings while both loops are fenced. **493 CPU checks** pass on the reconstructed candidate;
ledgers check Omni **64 owners / 664 fields** and vLLM **17 / 288**. Callback-private state, other
process/connector owners and remaining model/codec/output/batch/device ownership remain unverified.
Complete release, checkpoint/restore and integrated runtime/GPU qualification remain open. No GPU,
cloud action, upload, image build or new reservation occurred.

Earlier mapping ownership: [ADR-037](../adr/0037-local-shm-mapping-ownership.md) and
[CPU evidence](../verification/local-shm-mappings.md). An eleventh patch tracks every local SHM open
through construction and confirmed close, retaining partial/uncertain outcomes. The paused native
payload control reaches mapping retirement under the existing worker/output/payload fences and
validates the scoped ACK. **442 CPU checks** pass on the reconstructed candidate; ledgers check
Omni **64 owners / 663 fields** and vLLM **17 / 288**. Peer readers, decoded payloads, other connector
owners and remaining model/codec/device state are not covered. Full release, checkpoint/restore,
image/runtime attestation and GPU qualification remain open. No GPU, cloud action, upload, image
build or new reservation occurred.

Earlier transfer observation: [ADR-036](../adr/0036-disabled-native-kv-observation.md) and
[CPU evidence](../verification/disabled-native-kv.md). A tenth patch verifies declared/effective
disabled native KV transfer, including typed manager state, aliases, callbacks and injected routing
metadata. It never creates lazy resources or clears evidence. **396 CPU checks** pass on the
reconstructed candidate; ledgers check Omni **63 owners / 655 fields** and vLLM **17 / 288**.
Enabled KV-transfer/prefetch modes remain unsupported by this observation. Actual image/configuration
attestation, payload connector internals, remaining model/codec/device owners, complete release and
checkpoint/restore remain open. No GPU, image, cloud action, upload or new reservation occurred.

Earlier worker retirement work: [ADR-035](../adr/0035-idle-worker-feedback-retirement.md) and
[CPU evidence](../verification/idle-worker-feedback.md). A ninth patch retires six last-step feedback
references only after normal request/batch updates, output/payload idle checks and a device fence,
then rechecks owners. Constructor-disabled payload runtimes are observable without treating missing
required state as empty. **331 CPU checks** pass; ledgers check Omni **60 owners / 623 fields** and
vLLM **17 owners / 288 fields**. Whole-session absence and all-stage checkpoint/restore remain open.
No full runtime/CUDA test, GPU, image build, cloud action, upload or new reservation occurred.

Earlier output ownership work: [ADR-034](../adr/0034-worker-async-output-ownership.md) and
[CPU evidence](../verification/async-output-ownership.md). An eighth patch reserves bounded ownership
before execute/sample and retains asynchronous work until its original get_output succeeds. Normal
builder/copy consumption settles; errors and abandoned outputs stay uncertain. Native worker idle
observation now requires this settlement. The reconstructed candidate passes **285 CPU checks**;
the Omni ledger checks **59 owners / 606 fields** and the dependency ledger **15 owners / 264 fields**.
Full runtime/CUDA testing remains unrun. No image, GPU, cloud call, upload or reservation occurred.

Earlier worker ownership work: [ADR-033](../adr/0033-worker-payload-idle-observation.md) and
[CPU evidence](../verification/worker-payload-idle.md). A seventh patch observes receive/send loops
outside their payload-bearing iteration frames, refuses active callbacks or remaining maps and adds
paused worker/native controls with ownership rechecks. **261 CPU checks** pass on the reconstructed
candidate; the Omni ledger checks **53 owners / 569 fields**, and the dependency ledger remains
**12 owners / 238 fields**. Delayed model outputs, transfer-manager internals, complete absence and
checkpoint/restore remain open. Full upstream test collection was blocked by missing dependencies.
No GPU, image build, cloud call, source upload or compute reservation occurred.

Next specific ownership targets: remaining shared batch/device aliases and custom processor state,
executor result/exception ownership, callback-private state, other process/connector owners and model/
codec state. Worker mapping retirement and adapter loop/data/mapping observation now have tested
controls, and idle vocoder reference files/cache entries now have explicit retirement. Shared codec/
graph owners now have opt-in private Whole-Euler, HiFT/CFM-step and terminal Flow encoder retirement,
but other owners and composing
every per-stage owner under a global barrier are still missing. Disabled native KV
transfer has a tested component observation; enabling transfer/prefetch would need separate proof.
The new retirement covers six references, not complete absence. Abandoned/error output reconciliation
is not implemented in process; replacing a worker still requires old-execution reconciliation before
claiming capacity release. Complete state capture/restore remains the largest unfinished capability.
Reviewed built-in sampling cache references now have an idle retirement control; custom processors,
thinking-budget holders and fixed buffer contents remain separate. See the current composition handoff.

Earlier worker transport work: [ADR-032](../adr/0032-worker-receive-generation-fence.md) and
[CPU evidence](../verification/worker-receive-generation.md). The original source accepted late worker
payloads after cancellation/replacement. A sixth patch checks receive-registration identity after I/O
and before publication, including reuse of the same request object. The reconstructed candidate passes
**227 CPU checks**; the Omni ledger now checks **52 owners / 563 fields**, and the separate vLLM ledger
remains **12 owners / 238 fields**. This prevents stale local publication; worker-thread drain, async
outputs, complete absence and typed checkpoint/restore remain open. No full upstream runtime or GPU
test was run, and no image, cloud call, source upload or compute reservation occurred.

Earlier receiver work: [ADR-031](../adr/0031-confirmed-receiver-drain.md) and
[CPU evidence](../verification/receiver-drain.md). A fifth patch confirms chunk-receiver drain only
after in-flight reads return, rejects remaining state and fences re-registration through ACK publication.
The reconstructed candidate passes **203 CPU checks**; the Omni ledger is now **49 owners / 491 fields**
and the separate vLLM ledger remains **12 owners / 238 fields**. Other worker connector loops, async
outputs, remaining model/shared-codec owners and complete independent resource absence remain open.
No GPU, image build, cloud job, source upload or compute reservation occurred; full Wave 2 is not sealed.

Earlier ownership work: [ADR-030](../adr/0030-scheduler-ownership-and-finished-state.md) and
[CPU evidence](../verification/scheduler-ownership.md). Paused native inspection now reaches scheduler
request/page maps, including deferred frees. A guarded core -> worker -> Talker operation settles already
finished per-request maps/slots without another forward, checks ownership around device synchronization,
and refuses live or unobservable state. The four-patch candidate passes **185 CPU checks**. The Omni
ledger remains **46 owners / 478 fields**; a separate pinned vLLM ledger checks **12 owners / 238 fields**.
Complete worker/receiver/shared-codec absence remains unimplemented and release stays default-false.
Checkpoint/restore, candidate image, integrated GPU run and the full Wave-2 seal remain open. No GPU,
cloud job, source upload, image build or new reservation was performed.

Earlier continuation: [confirmed SHM cleanup](../verification/confirmed-shm-cleanup.md),
[ADR-029](../adr/0029-confirmed-shm-cleanup.md). A third reproducible patch adds sender-thread cleanup
acknowledgement and retains ownership records on partial writes/failed cleanup. **134 CPU checks** pass,
including 30 cleanup checks with real POSIX SHM and threads; the ledger now covers **46 owners / 478
fields**. This confirms tracked names only: mapped-reader/worker absence and native admission release
remain disabled. No GPU allocation, upload, image build or compute reservation occurred.

The [closeout checklist](../verification/wave2-closeout-checklist.md) maps the remaining five dependency
gates without weakening the run contract. Complete engine snapshot/restore is still unimplemented and
is the largest current uncertainty; substantial integration/probe work remains before paid qualification.

Earlier engine-source foundation: [state foundation evidence](../verification/engine-state-foundation.md)
and [ADR-028](../adr/0028-engine-state-foundation.md). The private patch series now implements bounded
model/selected-worker inspection, independent native barrier query and a dedicated idle-turn pause /
resume coordinator. The owner ledger covers 42 reviewed owners / 408 fields; 104 CPU checks cover
selected real source methods/classes and real CPU tensors. Full owner coverage and streaming pause
remain unfinished. Native generation/output counters are not platform epochs/journal cursors.

This also supersedes cleanup-only sufficiency below: transfer reclamation is queued as best effort.
All normal native release paths now require successful runner teardown, independent worker/transfer
absence and any stage reopen before admission release. The production absence verifier is still
unimplemented/default-false, so the source candidate retains capacity. No image build, GPU test or
additional compute reservation occurred. Current image pins and paid-run blocks remain unchanged.

## What exists

| Area | Evidence and practical limit |
|---|---|
| Protocol/directory | Generated contracts, CAS leases/epochs, fencing and local Postgres tests exist. Not a complete production service. |
| Wave-2 local path | Go WebSocket gateway -> generated process envelopes -> Python fake runner/engine; ordering, playback ACK, resume/rebind, fencing and local snapshot verification pass. See [Wave-2 evidence](../verification/wave2.md). |
| Agent/runner | Supervision, watchdog/self-fence and snapshot libraries exist. Local fake state serialization does not capture real GPU engine state. |
| Real-engine path | Python SidecarRunner -> pinned vLLM-Omni -> MiniCPM-o 4.5 on H100 generates audio, resumes a resident session and truncates public stored history. Mocked lease authority and simulated player; separate from the Go gateway path. |
| Experimental engine state | Reproducible source patches and local CPU proof for bounded diagnostics and an exclusive idle-turn barrier. No complete snapshot/restore, independent reclamation verifier, built image or GPU proof. See ADR-028. |
| Admission/placement | Conservative measured-profile validation and pure deterministic placement core are locally verified. Returns proposals; a Postgres activation transaction now commits capacity/epoch/launch intent and supports ready/release. Wired to local authenticated lifecycle, actual Python FakeEngine streaming and separate-agent lifecycle/media RPC. Production qualification remains. See [ADR-015](../adr/0015-conservative-placement-core.md). |
| Shared checkpoint storage | AES-GCM state/manifest, KMS wrapping interface/official client, immutable S3 writes and Postgres-fenced publication pass local emulator/FakeEngine cross-process tests. Library foundation; managed recovery, cloud policy/provider qualification and real-engine state capture remain. See [ADR-023](../adr/0023-encrypted-checkpoint-publication.md). |
| Metering/billing | Contracts, schema and gateway validation/sink seams exist. Durable ingest, idempotent fold, pricebook, invoice and credits remain. |
| Developer/product surfaces | SDK/CLI/console largely scaffolding or absent. No complete customer deploy -> create session -> use -> bill flow. |
| Operations | Fault catalog and test seams exist; full-system GPU chaos, authenticated production transport, WebRTC, managed checkpoint recovery/cloud storage qualification, fleet deployment and operational hardening remain. |

`cmd/sema-cp --dev-fake` runs a loopback HTTP lifecycle service using Postgres and simulated execution.
`--dev-python` now connects that service to actual Python FakeEngine children and authenticated gateway
WebSocket streaming; readiness, renewed lease propagation and close/reap are locally verified.
`cmd/sema-agent --dev-python` now runs a separate mutually authenticated lifecycle RPC service.
`cmd/sema-cp --dev-agent` drives it through generated gRPC; the agent independently confirms each lease
with the CP. This mode now carries lifecycle and media through mTLS RPC to the separate agent. Standalone `sema-gateway --dev`
uses an in-memory ledger; the integrated `--dev-python` flow uses Postgres. There is **no production end-to-end proof** of customer SDK ->
authenticated Go control plane/gateway -> supervised agent -> real model -> durable economics.

## GPU evidence we can honestly claim

Read [the GPU timeline](../verification/gpu-validation-status.md), [attempt 5](../verification/gpu-attempt-05.json)
and [attempt 6](../verification/gpu-attempt-06.md) for exact methodology and historical corrections.

- Pinned `openbmb/MiniCPM-o-4_5` on vLLM-Omni/H100 generated real audio. Model, image and workload
  revisions are recorded in the validation artifacts and [pins](../../infra/validation/pins.json).
- Attempt 5 retained the expected **20-character heard prefix**, excluded **33 unheard characters**,
  and resisted a late full ACK at an **840 ms playback frontier**. This proves the public stored-item
  projection. It does **not** prove acoustic word alignment or the private model's subsequent KV/input context.
- Resident reconnect worked over loopback (attempt 5: **15.934 ms**); this is not internet latency or
  cross-process/host recovery. Startup was hundreds of seconds, not a fast cold-start result.
- Corrected attempt 6 produced recurring output through the last consumed **1,383-second / 439-audio-chunk**
  checkpoint. It then received a provider shutdown error. **The continuous one-hour soak did not pass.**
  The final probe report was unavailable; stale attempt-5 data was rejected. Original shutdown cause is
  unresolved; exit 137 and post-cleanup termination status cannot establish OOM, timeout or preemption.
- The pinned binding lacks reversible generation pause and complete engine-state export/import.
  Transcript/history snapshots and reconnect cannot substitute for these capabilities.

No qualified per-session admission profile, capacity curve, safe shared packing density, Gate-B economics,
full heard-context reconstruction, crash/host restore or full GPU G1-G7 conformance is established.
The adapter remains checkpoint-disabled and non-packable. [ADR-016](../adr/0016-engine-session-state-qualification.md)
defines the required quiesce barrier, complete multi-stage state inventory, export/import verification,
authority checks and allocator instrumentation. It is a required design, **not implemented capability**.

The latest recorded local verification is **71 Python tests plus Ruff lint/format passing**. Post-attempt-6
failure-context and host-memory diagnostic fixes are locally tested, not GPU-retested. Local/fake
conformance, Go tests and simulator results do not close the real-engine qualification gates.

## Budget and operating state

Last verified activity: **all test containers stopped; no retry scheduled**. The managed reservation ledger
is **$28.666664 against $29.20 approved**, a conservative compute envelope, not actual invoiced spend or
proof of remaining spendable credit. See [budget ledger](../verification/gpu-budget.json). Do not infer
authorization for another run from an unused balance. No secrets belong in this memory. The user asked
for no extra JSONL progress recorder; none should be reintroduced as part of documenting status.

## Dependencies that determine the next work

1. **Resolve the engine capability path.** Assess upstream/documented pause, complete state capture and
   instrumentation against ADR-006/016. If infeasible, explicitly decide a narrower supported guarantee,
   another runtime/model, or a documented architectural revision. Do not hide unsupported behavior.
2. **Finish the bounded baseline qualification.** Any future approved run should preserve failure evidence,
   verify heard context at the claimed level, complete the continuous hour, and collect meaningful
   memory/cadence measurements. Whole-device observations alone are not per-session allocator profiles.
3. **Integrate the authority into serving.** The [activation foundation](../verification/durable-activation.md)
   now atomically commits reservations, epoch and launch intent, with ready acknowledgement and guarded
   release. An authenticated local service and agent reconciliation controller now exercise it with simulated execution.
   Extend the verified lifecycle/media RPC with durable recovery and recoverable execution discovery; add trusted
   profile freshness/ingest and tenant quotas before production placement.
4. **Close the product loop.** Real authenticated create/resume lifecycle, production transport/storage,
   usage ingest/billing, SDK/CLI, observability and executable failure tests; economics console follows data.
5. **Prove the business.** Select the world-model candidate (or explicitly document a primary swap), measure
   1/2/4/... concurrency at equal SLO/quality only when safe, integrate a genuine second architecture and
   secure production-like paid demand. Interview evidence can progress while engine work is unresolved.

Wave 2 has meaningful local evidence and partial real-GPU evidence; it is **not production-sealed**.
Wave 3's pure admission/placement core exists; the broader platform and strategic gates remain open.
New corpus research is not permission to mark gates passed, launch workloads or expand the scope.

Latest local engineering addition: [ADR-017](../adr/0017-durable-session-activation.md) and
[verification](../verification/durable-activation.md). The [pinned engine feasibility assessment](../verification/engine-state-feasibility.md)
confirms the current binding still needs an upstream/documented state-extension path; no new GPU proof.

Latest lifecycle integration: [ADR-018](../adr/0018-authenticated-local-session-lifecycle.md) and
[local HTTP/agent verification](../verification/session-lifecycle.md). Serving auth is currently static local
credentials, and execution in the runnable service is simulated; production inference remains unqualified.

Latest local Wave-2 integration: [managed Python streaming evidence](../verification/managed-python-streaming.md).
Local resident managed resume is now implemented with an integrated capacity-preserving epoch
transaction, RECOVERING intent, same-process rebind and cancellation-aware replay. This local
FakeEngine flow is separate from the real vLLM-Omni GPU probe and authenticated lifecycle RPC now passes locally; remote media and production qualification remain open.

Latest resume evidence: [managed resident resume](../verification/managed-resume.md), [ADR-020](../adr/0020-managed-resident-resume.md).
Failures retain capacity and pending handoff; retry reuses the committed epoch. This is local FakeEngine
proof only; real-GPU, crash/host recovery and production cross-gateway replay remain unqualified.

Latest transport evidence: [authenticated agent lifecycle RPC](../verification/agent-lifecycle-rpc.md),
[ADR-021](../adr/0021-authenticated-agent-lifecycle-rpc.md). Separate binaries, actual Python readiness,
mutual TLS, independent lease confirmation and disconnect-safe capacity retention pass locally.
Remote Envelope streaming now passes local FakeEngine tests; durable output recovery, execution
discovery and production fleet/PKI operations remain unfinished.

Latest data-plane proof: [bounded agent media RPC](../verification/agent-media-rpc.md),
[ADR-022](../adr/0022-bounded-agent-media-rpc.md). Separate binaries stream FakeEngine audio, preserve
resident resume across epoch rebind, detect stream gaps and retain capacity until confirmed stop.
Unknown/lost output cannot silently reattach; durable gap recovery and real-GPU qualification remain open.

Latest storage foundation: [encrypted checkpoint evidence](../verification/encrypted-checkpoints.md),
[ADR-023](../adr/0023-encrypted-checkpoint-publication.md). Two separate Python FakeEngine processes
round-trip adapter state through encrypted shared objects and a real Postgres index. Old-owner publication,
interrupted uploads, corruption fallback and pin/tenant checks pass locally. S3/KMS are emulated, not
actual cloud qualification. No supervised-agent capture/apply or automatic managed recovery is wired yet.
Restored bytes require adapter verification and a live lease check at apply; stored cursors alone do not
repair a stream gap. Host I/O budgets, retention, tenant cloud policy and key operations remain open.

Latest production execution boundary: [real-runner evidence](../verification/real-runner-readiness.md),
[ADR-024](../adr/0024-real-engine-runner-boundary.md). The normal Python entry now uses the real sidecar;
FakeEngine remains an explicit fault-test/dev fixture and is not imported by the production entry path.
Configured real-agent mode verifies binding/model pins and uses the existing authenticated lifecycle/media
RPC. Local Go/Python/native-WebSocket fixture tests verify asynchronous output, idle lease expiry,
native receipt binding, bounded/compacted playback and real binding rejection of checkpoint requests.
No real snapshot or managed GPU restore is produced. Native removal confirmation is also missing, so
the real mode retains reservations on stop rather than equating transport close with native absence.
The bundled CP still has dev identity/policy/profile configuration. The offline
[GPU preflight](../verification/gpu-wave2-readiness.json) rejects full sealing before cloud spend.
Engine state hooks, private context, allocator probes, integrated GPU qualification and the continuous
hour remain missing. The platform is not production-ready or Wave-2 sealed; no additional GPU spend
or upload was authorized/performed. See the evidence document for the concrete next prerequisites.

Latest native-release work: [ADR-025](../adr/0025-native-session-release-ack.md) and
[local verification](../verification/native-session-release.md). The documented session.close /
session.closed exchange is now implemented. Exact native/platform/model identity is checked; healthy
confirmed stop plus child reap returns capacity, while lost acknowledgements and dead workers retain it.
This supersedes the missing healthy-stop implementation above; crashed/unknown execution discovery
still needs independent verification. GPU probes now fail overall without a matching native release ACK.
Native resource reuse has not been GPU-tested. The [run/thesis acceptance contract](../verification/wave2-run-contract.md)
separates an optional direct-runtime baseline from integrated full Wave-2 qualification and Gate-B
economics. [Offline baseline preview](../verification/gpu-next-baseline-plan.json) is hypothetical:
the recorded $29.20 approval is unchanged; no new reservation or allocation was made.

User decision: **finish full-qualification prerequisites first**; the optional $10 baseline was not
approved. Keep GPU allocation blocked and do not treat the hypothetical $39.20 preview as an allowance.

Latest prerequisite implementation: [native event receipts](../verification/native-event-receipts.md),
[ADR-026](../adr/0026-native-event-consumption-receipts.md). Gateway acceptance now reaches the real
engine's journal ACK through its own authenticated RPC/process command; control/text events participate
alongside audio. Consumption remains separate from heard playback and durable replay. Missing/forged/
stale receipts, native gaps, terminal resync conditions and old-agent compatibility failures are explicit.
Pending native events are bounded; local tests do not prove actual GPU journal retention or density.
Readiness separates missing runnable probes/contracts from GPU evidence that the eventual run must
produce, avoiding a requirement to pass a GPU test before being technically allowed to run that test.
The [engine state workplan](../verification/engine-state-extension-workplan.md) identifies inspected
owners, required all-stage inventory, interface dependencies and acceptance tests. It is a design and
source assessment, not implemented pause/export/import. Those engine APIs remain the principal blocker.

User direction now permits **experimental engine modifications**; no upstream push/PR is required or
authorized. [ADR-027](../adr/0027-experimental-engine-extension.md) records the change to the earlier
no-fork rule. Source stays in a separate checkout with a reproducible patch series in `engine/`.
The requested [engine and platform scale plan](../plan/09-engine-and-platform-scale.md) gives concrete
state owners, barrier/restore semantics, privacy/durability decisions and E0-E6/S1-S4 acceptance gates.
It is a staged plan, not complete engine-state support or a fleet capacity claim.

Latest correction: [explicit resource-release evidence](../verification/engine-release-extension.md).
Executing isolated methods from the original pinned manager confirms that it emits session.closed even
when stage cleanup fails and native admission remains held. This supersedes the earlier terminal-only
release inference in ADR-025. The real sidecar now requires resources_released=true; legacy/failed
signals retain platform capacity. An experimental patch emits true only after successful teardown and
resource/slot cleanup. Ten source-isolated CPU checks plus 64 adapter/bench and 43 validation tests pass;
targeted local supervisor/Postgres race checks pass. No full upstream runtime suite, candidate image
build, GPU test or new compute reservation was performed. All paid launcher modes reject the current
missing release contract before reservation/auth/upload. Current pins are unchanged and full Wave 2
remains blocked. Complete pause/export/import, causal heard context and allocator hooks are still absent.
