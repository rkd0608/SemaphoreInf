# Wave-2 closeout: remaining dependency gates

Updated 2026-11-05. A status map of the existing [run acceptance contract](wave2-run-contract.md) and
[engine/platform plan](../plan/09-engine-and-platform-scale.md), not a change to their requirements.
No additional compute is approved by this document. Unsupported operations cannot be waived by a soak.

Execution-priority correction: [scope control and the next bounded milestone](wave2-scope-control.md).
The [development profile and state-provider map](wave2-state-provider-map.md) are now frozen; actual
coordinated state export/import/activation is absent. The first
[Thinker/streaming CPU component codec](stage0-component-state-codec.md) now works; establish actual
selected-path survivors and compose the full path. Do not default to another isolated ownership patch. The gates below
still apply to full closeout; unrelated optional modes and hypothetical failures do not expand them.

Latest integration: [private paused native/worker capture](stage0-worker-capture.md) reaches that
codec while preserving resident requests. It is CPU-only and has no frontend-authorized publication
or worker restore/activation. It does not pass the full state-lifecycle gate or enable a GPU attempt.
Latest data work: [committed AR KV and explicit host copies](ar-kv-component.md). The value component
round-trips on CPU. Patch 23 adds [isolated native page reservation/copy/discard](native-kv-target.md),
with a caller-supplied Request and no scheduler/worker registration or activation. Complete request/RNG/
device restore and all-stage composition remain missing.

Latest metadata integration: [native AR request capture/RNG staging](native-ar-request-state.md)
supplies fresh native request objects to the KV target and corrects its native worker-wrapper binding.
Worker registration, waiting queues/counters, process RNG application, other-stage/device restoration
and all-stage activation remain required; the full state-lifecycle gate is not passed.

Latest parked-target integration: [AR registration and native next-input preparation](quarantined-ar-installation.md)
restores holding/deferred queues, waiting count and cached worker owners while retaining quarantine.
The next native append rebuilds batch/page-table/sampling metadata in CPU tests. Native/public all-stage
wiring, model/audio/device apply, process RNG, activation and integrated qualification remain open.

## Distance to a useful full GPU qualification run

| Gate | Current evidence | Work still required before a full run |
|---|---|---|
| 1. Complete ownership and cleanup | Bounded model/worker/scheduler/KV census; Omni 84-owner/915-field and vLLM 22-owner/348-field ledgers; SHM/receiver and worker/adapter controls; Talker/feedback/reference and built-in sampling-cache retirement; opt-in private codec/terminal Flow encoder graph retirement, local output-prefix drain and execute/sample Future-object observation; output-work and disabled native-KV checks | CUDA graph-lifetime proof; fixed batch/device buffers, remaining codec/model/output/executor and external-result/custom-processor/callback/other-process ownership; output queue tails and uncertain-worker reconciliation; portable capture rules. Compose all per-stage owners and implement/wire independent whole-session absence verification. Enabled native-KV modes need separate proof if configured. |
| 2. Real state lifecycle | Dedicated idle-turn resident barrier and query; encrypted storage library tests; private Stage0 and committed full-attention KV component capture/detached CPU restore; explicit host-copy code; isolated native target page reservation/copy/discard; native request/private RNG staging; quarantined parked AR registration and native next-input metadata preparation | Complete all-stage/delivery/heard barrier, native/runner restore wiring, process RNG application, remaining position/device state, Thinker and Talker/codec apply, bounded full-size transport, verified activation and model continuation. Current engine has no complete checkpoint/restore implementation. |
| 3. Test the actual state claims | Public stored-history GPU evidence and local native journal receipts | Implement private next-input heard-history comparison, per-session/shared allocator hooks and runnable restore/corruption/stale-owner/fault probes. |
| 4. Exact integrated candidate | Reproducible twenty-five-patch source candidate and frozen development deploy; local platform components and authenticated agent RPC | Configure production CP identity/policy/measured-profile path, connect real engine controls/managed recovery/storage, validate effective deployment/SLOs and build/attest the exact image and dependencies. Full upstream runtime checks remain. |
| 5. Hardware qualification | Earlier single-session GPU audio/resident resume; hour remains unpassed | Obtain explicit bounded compute approval, fail fast on the short actual-stack gates, then complete fault/restore/release/reuse/memory checks and a continuous 3,600-second session. |

Gates 1 and 2 are partially implemented. Gate 2's complete snapshot/restore path is the largest current
engineering uncertainty. Gates 3 and 4 still require substantial implementation and integration; Gate 5
is unpassed. Test counts measure regressions, not a completion percentage. A defensible completion date
needs evidence that the complete state path works; no calendar or guaranteed one-run closure is claimed.

## Critical path to the first full GPU attempt

The user asked on 2026-11-05 how much longer. The current planning category is **multiple focused
engineering days, potentially longer**. This is a low-confidence scope assessment, not a delivery date.
The largest unknown is a working all-stage export/restore path; it has not been implemented. More CPU
checks and owner declarations alone cannot justify a near-complete estimate.

Finish these four engineering blocks before proposing a full qualification budget:

1. Implement and demonstrate actual all-stage save/staged restore/activation and continuation, with
   coherent input/output/heard boundaries and failure cleanup. A complete CPU state round-trip is the
   next major uncertainty-reduction milestone, without implying CUDA fidelity. Current detached data
   components plus quarantined parked AR installation still lack model/audio/device apply, process RNG
   application, native/runner all-stage control wiring and coordinated activation/continuation.
2. Complete and wire the independent whole-session cleanup verifier for the exact qualification path,
   including each model stage and its transfer/device owners. Current partial receipts cannot replace it.
3. Implement the private heard-context comparison and per-session/shared allocator probes, plus the
   corruption, stale-owner and recovery fault cases needed by the run contract.
4. Integrate the real control-plane/runner/state path and exact deployment/image/dependencies, complete
   the required runtime checks, and verify the fail-fast qualification harness before paid execution.

Once those prerequisites pass and a bounded budget is approved, the GPU proof still includes a
continuous useful-output session of at least 3,600 seconds, plus short functional/fault checks and
startup. Hardware failures may require further engineering and separately approved retries. No date,
one-attempt success, compute allowance or lowered acceptance is implied by this planning assessment.

Distance update after the 2026-11-05 request to finish the remaining work: the first AR KV value codec
and host-copy code reduce a concrete data gap, but a native all-stage target still cannot restore and
continue. Keep the planning category at **multiple focused engineering days, potentially longer**.
Narrow it only after that complete path works; source/test counts do not provide a delivery estimate.
The current 64-MiB private component cap is an engineering guard: larger retained state needs a bounded
transport/streaming path and measured workspace/admission sizing. Do not silently lower context/SLOs
or treat a small component round trip as full-profile qualification.

## Conditions for closing Wave 2

The exact configuration must satisfy every required proof in the run acceptance contract: integrated
real serving, continuous stability, ownership/fencing, resident continuity, actual durable state recovery,
reversible backpressure, measured resource accounting and the declared production operations. Collect
configuration-bound evidence and preserve failures. New engine or deployment changes invalidate relevant
results and require targeted requalification; a failed paid run never grants an automatic retry.

A Wave-2 pass qualifies that model/image/deployment/workload and tested fault scope. Concurrency/density
Gate B, a second model, fleet scale, customer willingness to pay and broader production rollout remain
separate milestones. No number of CPU checks can establish their GPU, economic or customer outcomes.

Latest implementation evidence: [state foundation](engine-state-foundation.md) and
[confirmed SHM cleanup](confirmed-shm-cleanup.md), and [scheduler ownership](scheduler-ownership.md).
Latest receipt scope: [confirmed receiver drain](receiver-drain.md). Latest correctness fix:
[worker receive generation](worker-receive-generation.md), with 227 CPU checks in the six-patch suite.
Latest ownership observation: [worker payload idle](worker-payload-idle.md), with 261 CPU checks in the
seven-patch suite. It observes payload-loop frames/maps only, without complete absence or admission claims.
Latest output-work evidence: [async-output ownership](async-output-ownership.md), with 285 CPU checks
in the eight-patch suite. Successful consumption settles work; abandonment/error remains uncertain.
Latest reference-retirement evidence: [idle worker feedback](idle-worker-feedback.md), with 331 CPU
checks in the nine-patch suite. This retires six fields, without proving whole-session resource absence.
Latest transfer-mode evidence: [disabled native KV](disabled-native-kv.md), with 396 CPU checks in the
ten-patch suite. This completes the disabled component's implementation/local checks, not the full gate.
Latest mapping evidence: [connector-local SHM mappings](local-shm-mappings.md), with 442 CPU checks in
the eleven-patch suite. Native mapping retirement covers one connector's local opens, not peer readers,
decoded payloads, other connector owners or complete absence.
Latest scheduler transport evidence: [chunk-transport idle](chunk-transport-idle.md), with 493 CPU
checks in the twelve-patch suite. This retires adapter loop/log traceback references and observes
declared adapter data/local mappings; callback-private and other-process ownership remain separate.
Latest model cleanup: [idle vocoder references](vocoder-reference-retirement.md), with 548 CPU checks
in the thirteen-patch suite. This retires tracked reference files and declared feature/setup entries;
shared codec/graph aliases and whole-session absence remain unverified.
Latest graph lifetime evidence: [private Whole-Euler retirement](private-codec-graph-retirement.md),
with 590 CPU checks in the fourteen-patch suite. It is opt-in and off by default; actual CUDA capture/
reset, HiFT/encoder/other codec owners and whole-session absence remain unverified.
Latest auxiliary graph evidence: [private HiFT/CFM-step retirement](auxiliary-codec-graph-retirement.md),
with 627 CPU checks in the fifteen-patch suite. Flags stay off; actual CUDA behavior, encoder shared/
exact/sentinel retirement and whole-session absence remain unverified.
Latest encoder graph evidence: [terminal private Flow encoder retirement](encoder-graph-retirement.md),
with 672 CPU checks in the sixteen-patch suite. Declared shared/exact/sentinel graph owners have an
opt-in terminal close; the stage must be rebuilt to serve again. Actual CUDA behavior, external aliases,
allocator release and whole-session absence remain unverified. Defaults stay off.
Latest sampling evidence: [idle built-in sampling retirement and composition handoff](idle-sampling-processors.md),
with 712 CPU checks in the seventeen-patch suite. Declared built-in request/cache owners have a guarded
idle control. Fixed buffers, custom state, executor/output/other aliases, allocator release and global
absence verification remain open. No complete verifier or checkpoint capability is enabled.
Latest local output evidence: [opt-in output-prefix drain](local-output-prefix.md), with 733 CPU
checks in the eighteen-patch suite, including real local ZeroMQ and pinned encoder code. Every earlier
local frame must settle before confirmation. Queue tails, peer/heard delivery, executor Future owners,
full runtime/GPU and whole-session absence remain unverified. The option defaults off.
Latest execution-Future evidence: [local ownership and native observation](execution-future-ownership.md),
with 763 CPU checks in the nineteen-patch suite. Normal completion and actual registered Future-object
retirement are required. External results/callback-private owners, other operations, fixed buffers,
complete cleanup/state recovery and integrated runtime/GPU remain unverified. Defaults stay off.
Current pins remain unchanged and offline paid-run
readiness stays blocked. The next concrete work is the bounded profile/state-lifecycle milestone above;
selected-path cleanup verification remains required before full closeout. No further GPU budget is implied.
