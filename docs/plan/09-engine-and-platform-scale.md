# 09 — Engine extensions and platform scale

2026-11-04. Engineering plan requested by the user, grounded in the current platform and pinned
vLLM-Omni source. This is a build plan, not a claim that these guarantees are implemented or measured.
[ADR-027](../adr/0027-experimental-engine-extension.md) permits experimental engine changes.

Execution priority updated 2026-11-05: [Wave-2 scope control](../verification/wave2-scope-control.md).
The [development profile and source provider map](../verification/wave2-state-provider-map.md) are
frozen. The first [Thinker/streaming CPU component codec](../verification/stage0-component-state-codec.md)
is implemented; complete all-stage export/import/activation is absent. Establish surviving per-stage
state, device providers and composition. Admit further component fixes only against this path or observed safety
failures; defer unrelated modes/optimization. Existing acceptance and capability gates are unchanged.

Latest data provider: [committed full-attention KV / host copies](../verification/ar-kv-component.md).
The value component round-trips on CPU; native request/allocator/RNG/device restore, audio stages and
coordinated activation remain on the critical path. No source test count establishes a GPU closeout date.

Current execution: [ADR-028](../adr/0028-engine-state-foundation.md) and
[CPU/source evidence](../verification/engine-state-foundation.md). E0 has reproducible source patches;
E1 has 42 reviewed owners / 408 fields and bounded model/worker diagnostics; E2 has a dedicated
idle-turn coordinator and query. E1/E2 are not complete: scheduler/shared-owner coverage, delivery
frontiers and general pause remain open. Cleanup now requires independent absence verification, whose
production implementation is still missing. E3–E6 remain open; no paid run or image build is enabled.
Newer progress: [ADR-029](../adr/0029-confirmed-shm-cleanup.md) implements acknowledged tracked-SHM
cleanup; current ledger is 46 owners / 478 fields and 134 CPU checks pass. This does not complete
whole-session absence or E1/E2. See the [closeout map](../verification/wave2-closeout-checklist.md).
Latest source implementation: [scheduler ownership evidence](../verification/scheduler-ownership.md)
and [ADR-030](../adr/0030-scheduler-ownership-and-finished-state.md). Four reproducible patches pass
185 CPU checks, with a separate 12-owner / 238-field vLLM declaration ledger. Paused native inspection
includes scheduler/deferred KV ownership and finished Talker settlement has pre/post ownership fences.
E1/E2 remain partial; complete release verification, export/import and E3–E6 are still open.
As of 2026-11-05, [receiver-drain evidence](../verification/receiver-drain.md) and
[ADR-031](../adr/0031-confirmed-receiver-drain.md) add the fifth source patch. The CPU suite passes
203 checks; the Omni ledger is 49 owners / 491 fields. This closes the chunk-adapter receiver receipt
portion, not whole-worker absence, full state support or any GPU gate.
The sixth patch, [ADR-032](../adr/0032-worker-receive-generation-fence.md), fixes reproduced stale
worker payload publication after cancellation/replacement. [CPU evidence](../verification/worker-receive-generation.md)
records 227 passing checks and a 52-owner / 563-field Omni ledger. Complete worker drain and the
state lifecycle remain unfinished; this does not close a full gate.
The seventh patch, [ADR-033](../adr/0033-worker-payload-idle-observation.md), adds a nonblocking paused
native observation of worker payload-loop frames and declared maps. [CPU evidence](../verification/worker-payload-idle.md)
records 261 passing checks and a 53-owner / 569-field Omni ledger. Delayed model outputs, transfer
internals, complete absence and the state lifecycle remain open.
The eighth patch, [ADR-034](../adr/0034-worker-async-output-ownership.md), tracks V1 output work
before launch through successful asynchronous consumption and requires that settlement for native idle
observation. [CPU evidence](../verification/async-output-ownership.md) records 285 passing checks;
the ledgers cover Omni 59 owners / 606 fields and vLLM 15 / 264. Remaining batch/device/output and
transfer internals, uncertain-worker reconciliation and full state support remain open.
The ninth patch, [ADR-035](../adr/0035-idle-worker-feedback-retirement.md), retires selected
last-step references after normal batch updates and output/payload/device fences. It verifies the
constructor-disabled payload case explicitly. [CPU evidence](../verification/idle-worker-feedback.md)
records 331 passing checks; the ledgers cover Omni 60 / 623 and vLLM 17 / 288. This remains a partial
cleanup milestone; complete state lifecycle and the integrated GPU critical path are still open.
The tenth patch, [ADR-036](../adr/0036-disabled-native-kv-observation.md), verifies the disabled
native-KV component while admitting metadata-only startup routing configuration. It rejects remaining
or unknown runtime owners and enabled transfer modes. [CPU evidence](../verification/disabled-native-kv.md)
records 396 passing checks, Omni 63 / 655 and vLLM 17 / 288. Payload connector and model/device absence,
complete state support and integrated hardware qualification remain open.

The eleventh patch, [ADR-037](../adr/0037-local-shm-mapping-ownership.md), tracks all connector-local
SHM mappings through construction and confirmed close, retaining uncertainty. Paused native/worker
controls observe retirement under payload-loop fences with scoped ACK validation.
[CPU evidence](../verification/local-shm-mappings.md) records 442 passing checks, Omni 64 / 663 and
vLLM 17 / 288. Peer/other connector and decoded-payload ownership, complete release, state recovery
and integrated hardware qualification remain open.

The twelfth patch, [ADR-038](../adr/0038-chunk-transport-idle-observation.md), retires scheduler
transport loop frames and failed-request references held by exception-object log arguments. Its
paused native control observes declared adapter data and local mappings while both loops are fenced,
with scheduler/request/adapter identity checks. [CPU evidence](../verification/chunk-transport-idle.md)
records 493 passing checks, Omni 64 / 664 and vLLM 17 / 288. Callback-private/other-process state,
whole-session cleanup, complete state support and integrated hardware qualification remain open.

The thirteenth patch, [ADR-039](../adr/0039-idle-vocoder-reference-retirement.md), explicitly retires
tracked idle vocoder reference files and declared backend feature/setup cache entries while preserving
normal finish/caching. Worker/native output/payload/device/scheduler fences protect the operation;
uncertainty retains tracking. [CPU evidence](../verification/vocoder-reference-retirement.md) records
548 passing checks, Omni 65 / 698 and vLLM 17 / 288. Shared codec/graph aliases, whole-session cleanup,
complete state support and integrated hardware qualification remain open.

The fourteenth patch, [ADR-040](../adr/0040-private-whole-euler-graph-retirement.md), introduces
opt-in private capture pools/streams for separate Whole-Euler arena/slot groups and guarded retirement
after resident handles return. Uncertain private teardown blocks reuse.
[CPU evidence](../verification/private-codec-graph-retirement.md) records 590 passing checks, Omni
69 / 762 and vLLM 17 / 288. CUDA capture/reset is untested, the flag defaults off, and HiFT/encoder/
other owners, whole-session cleanup, complete state support and integrated qualification remain open.

The fifteenth patch, [ADR-041](../adr/0041-private-hift-and-cfm-graph-retirement.md), adds opt-in
private HiFT/CFM-step generations and guarded pair retirement under the existing native/worker/model
checks. Uncertain warmup/capture/teardown blocks reuse. [CPU evidence](../verification/auxiliary-codec-graph-retirement.md)
records 627 passing checks, Omni 72 / 811 and vLLM 17 / 288. Actual CUDA behavior is untested and
defaults stay off. Encoder shared/exact/sentinel retirement, global cleanup verification, complete
state support and integrated hardware qualification remain open.

The sixteenth patch, [ADR-042](../adr/0042-terminal-private-encoder-graph-retirement.md), adds opt-in
terminal Flow encoder shared/exact/sentinel graph retirement and partial-capture ownership. The model
deduplicates encoder aliases; retired wrappers require a rebuilt stage before serving again.
[CPU evidence](../verification/encoder-graph-retirement.md) records 672 passing checks, Omni 75 / 854
and vLLM 17 / 288. Defaults stay off and CUDA behavior is untested. Remaining owner review, composing
the complete cleanup verifier, real typed state save/restore and integrated qualification remain open.

The seventeenth patch, [ADR-043](../adr/0043-idle-builtin-sampling-retirement.md), adds explicit idle
retirement of reviewed built-in sampling cache references. Empty request state and stable aliases are
required; uncertain outcomes poison reuse. Normal inference and fixed buffers are preserved.
[CPU evidence/composition handoff](../verification/idle-sampling-processors.md) records 712 checks,
Omni 75 / 854 and vLLM 21 / 305. Fixed batch/device buffers, executor/output owners, custom state,
remaining aliases, global cleanup verification, complete state support and integrated qualification remain open.

The eighteenth patch, [ADR-044](../adr/0044-local-output-prefix-drain.md), adds opt-in output-thread
per-frame ownership and Future-based local prefix confirmation. Earlier local trackers complete and
serialization buffers retire before acknowledgement; queue tails and peer/heard output remain separate.
[CPU/local ZeroMQ evidence](../verification/local-output-prefix.md) records 733 checks, Omni 79 / 874
and vLLM 21 / 305. Defaults stay off. Executor Future/result/callback owners, fixed buffers, other
aliases, whole-session cleanup, complete state support and integrated qualification remain open.

The nineteenth patch, [ADR-045](../adr/0045-local-execution-future-ownership.md), adds opt-in local
execute/sample Future ownership and native empty-batch-queue observation. Normal completion and actual
object retirement are both required; original interfaces and phase locks remain intact. A reentrant
lock handles weakref callbacks during GC. [CPU evidence](../verification/execution-future-ownership.md)
records 763 checks, Omni 82 / 883 and vLLM 21 / 305. Defaults stay off. External results/callback-private
owners, fixed buffers, full cleanup, complete state recovery and integrated qualification remain open.

## 1. Outcome and scope

Build a session-serving platform that runs realtime inference with retained model state, survives the
failures its declared continuity class covers, and increases **successful session-minutes per GPU-hour**
at an agreed quality and latency. A persistent open socket alone is not success.

Start with MiniCPM-o 4.5 to qualify the current integration, one region, one accelerator class and one
pinned deployment configuration. Preserve the product's world-model/AR-video candidacy track; using
MiniCPM-o for qualification does not silently change the primary product strategy. Add a second
architecture through the same contracts before advertising broad model portability.

Growth order: one correct session → measured concurrency on one engine → several hosts → an isolated
regional serving group → multiple groups/regions when customer demand and economics justify them.
There is no assumed sessions-per-GPU figure or promised fleet capacity. Each depends on measurements.

## 2. Keep authority, tensor mechanics and delivery separate

```mermaid
flowchart LR
    App[Customer application] <--> GW[Gateway and session credentials]
    GW <--> Runner[Supervised runner and adapter]
    Runner <--> Engine[Versioned engine control and realtime data]
    Engine --> Stages[GPU stages and session state owners]
    CP[Go control plane] --> PG[(Postgres ownership and intents)]
    CP --> Agent[Agent and execution inventory]
    Agent --> Runner
    Agent --> Engine
    Agent --> Store[(Encrypted snapshot objects)]
    GW --> CP
```

| Boundary | Responsibility | Scale rule |
|---|---|---|
| Control plane / directory | Tenant policy, quotas, ownership CAS, desired operations, reservations, metering receipts | Go modular monolith initially; bounded reconciliation and indexed per-session transactions |
| Gateway | Session authentication, transport, sequencing, heard ACK validation, routing and bounded delivery | Horizontal connections; explicit stream ownership and recovery semantics |
| Agent | Verify leases, supervise processes/containers, execution inventory, drain, state I/O and resource reconciliation | One execution registry per host; per-session locks and bounded shared worker pools |
| Runner / adapter | Translate the neutral session contract, validate grants, map output/heard cursors, orchestrate native operations | Keep stateful lifecycle in one serialized session controller; avoid blocking media on long state transfers |
| Engine framework | Native session identity, admission, barrier coordination, stage fencing and resource accounting | Model-neutral control; retain engine-native batching and scheduling |
| Model/stage owners | Exact tensor/cache/codec state, positions, RNG and model-input construction | Explicit versioned implementations for each supported architecture |

The engine must not become a second Postgres authority. It receives narrowly scoped, authenticated
execution grants from the supervisor, bound to engine instance, native/platform session, operation and
ownership generation. Validate those again at state activation. A restarted engine has a new instance
identity; an old native session ID/token must not attach to a replacement process.

Current runner lease checks read a parent-confirmed local deadline; they do not all query Postgres.
Current RPC boundaries still independently check authority. Measure those calls before reducing them.
Any future caching/batched renewal must preserve the fencing bound and fail closed on expiry; a cache
cannot mint another owner's validity or allow overlapping ACTIVE owners.

## 3. Engine development and release discipline

Keep a small, versioned patch series over an immutable upstream base in a separate checkout. Build a
candidate image with recorded source commit, patch hashes, dependency versions, model revision,
deployment YAML and image digest. Verify the running engine reports the expected extension/schema;
operator configuration alone is not remote attestation. Public client events must not grant internal
checkpoint, allocator or execution-control access.

Separate a release-safety patch, barrier support, state codecs, import, and instrumentation so failures
can be isolated. Maintain a capability matrix per engine/model/deploy revision. Support must mean the
operation exists and passes its required checks; configuration booleans cannot manufacture support.
Do not update the production candidate or GPU pins merely because a patch applies.

Private changes do not need an upstream merge. They do require our own regression/rebase work and
dependency review. Upstream contribution is optional and requires a separate explicit instruction.
Cross-version snapshot migration is unsupported initially: drain or restore on a compatible pinned
image. Keep known-good images and test rollback without asking an older engine to read newer state.

## 4. Inventory every mutable owner before claiming complete state

The inspected source goes beyond the public plugin dataclass. These are concrete starting points,
not an exhaustive or runtime-certified inventory:

| Owner in the pinned source | State that must be settled and represented |
|---|---|
| `engine/duplex/session/{manager,runner,context,model_channel}.py` | Mailbox, append tasks, accepted work, native turn/fence, stage request bindings, pending continuation, deadlines and reservations |
| `engine/duplex/session/{engine_session,playback_ledger,history_calibration,tool_calls}.py` | Response/history state, generated/accepted/heard cursors, deferred calibration and tool-call lifecycle |
| `model_executor/models/minicpmo_4_5/duplex/stage0.py` | Streaming processor, audio buffer/index, context embeddings/token IDs, window units, prepared/staged prefill, streaming audio KV and pending speech state |
| `model_executor/models/minicpmo_4_5/minicpmo_4_5_omni_tts.py` | `_request_audio_states`, `_request_condition_states`, `_request_codec_device_states` and their request-to-slot mapping |
| `model_executor/models/minicpmo_4_5/minicpmo_4_5_code2wav.py` and `batched_token2wav.py` | Per-request codec/vocoder state, chunk/epoch, prompt ownership, overlap/attention/convolution state and shared-cache references |
| V1/V2 workers, scheduler/KV allocators and connectors | Actual page contents/positions, request sampling/RNG, transfer completion and outstanding results; inventories differ by worker implementation |
| Frontend attachment registry, journal and adapter | Resume identity, event sequence, confirmed consumption, delivery frontier, heard mapping and logical sequencing |

List each field as persisted, immutable/referenced, reconstructible, or unsupported, with an owner and
reason. Trace opaque processor/backend objects into the actual pinned dependency too. Do not serialize
Python tasks, sockets, locks, CUDA events, raw device pointers or graph slot IDs. Recreate tasks from
typed state and remaining deadlines on the destination clock. Shared weights remain deployment assets;
per-session snapshots bind their revisions, not duplicate weight tensors.

Implement only one worker/deployment path first. V1 proof does not qualify V2, a different precision,
graph policy, tensor-parallel layout or codec backend. Unaccounted mutable state blocks export.

## 5. A real barrier is the first state milestone

Add a privileged, versioned native control surface, separate from public media input. The following are
proposed operations, not API calls currently supported by the pinned image:

| Operation | Required result |
|---|---|
| Inspect capabilities / execution | Exact engine instance, revisions, supported boundary and owner inventory |
| Quiesce | Barrier ID, accepted/consumed input frontier, output frontier and state generation after all owners settle |
| Export | Bounded component descriptors/stream, digests and a coherent manifest for that barrier |
| Stage import / activate | Fully verified state in a nonemitting target, then explicit activation under a current grant |
| Resume | Same paused state generation becomes runnable once; timers restart against the new clock |
| Close / inspect release | Successful cleanup and exact execution absence; terminal and cleanup-pending remain distinct |
| Inspect test context / allocation | Controlled evidence of actual next-input state and owned memory without raw content in logs |

For quiesce, atomically stop new session work at a declared boundary, account for work already accepted,
settle/capture every participating stage and connector, and acknowledge a final output watermark. Queued
input must have an explicit ownership/cursor, not disappear while ingress is paused. No later output may
escape until authorized resume. CUDA synchronization is scoped to participating work, with an explicit
timeout and measured impact on other sessions; a global device stall is not a scalable per-session pause.

Begin with a turn-boundary barrier to validate ownership and codecs. Advertise only that boundary.
Then implement the safe media-chunk boundary needed for reversible backpressure during generation.
A turn-only checkpoint does not satisfy a streaming pause gate. Cancellation, process freeze and
socket disconnect never stand in for reversible pause. Keep a reserved control path so media
backpressure cannot prevent pause, fencing or stop.

Operations carry an idempotency key and expected native/state generation. Persist platform intent
before dispatch; record exact native results. Timeout means uncertain outcome, not failed/no effect.
Reconcile/query the same operation instead of issuing a new capture/import/activation. Incomplete
barriers cannot be reported PAUSED, and cannot trigger destructive eviction. Lease expiry always
removes emission authority; uncertain cleanup retains capacity.

## 6. Snapshot and restore protocol

Export typed metadata plus bounded tensor/component streams from one acknowledged barrier. Describe
component identity, owner, schema, dtype, dimensions, byte count, checksums, quantization/layout and
required dependencies. Reject unexpected/missing components, duplicate names, overflow and excess
sizes. No pickle, arbitrary object reconstruction, or client-controlled paths. Reconstruct shared
allocator mappings and graph slots rather than loading stale addresses into another process.

Use the existing encrypted storage foundation, extending its bounded blob interface to component
streaming for real snapshots. Publish encrypted components before the encrypted manifest and directory
index. Bind tenant/session, model/engine/profile/schema, barrier, state and ownership generations, all
input/output frontiers and heard ledger. Retain plaintext digests and sensitive context inside encryption.
Bound pinned host memory, CPU, disk and upload bandwidth per host/tenant; reject or defer safely before
capture can exhaust resources. Measure copy-on-write/async strategies before adopting them.

Import into a quarantined target with output and client input disabled. Check the current owner, image,
model/deploy/schema, complete inventory and every component before allocation/installation. Recheck
authority immediately before activation. Require native restore acknowledgement and commit ACTIVE
only through the directory. If activation fails or becomes uncertain, retain intent and reservation;
never cold-start under the same logical identity as if restore succeeded. Reconcile both source and
target to bound duplicate state memory and prevent two authorized emitters.

Initially restore only across compatible hosts with the same engine/model/deploy and supported hardware
layout. Host recovery, in-place resume, resident reconnect and live migration have distinct test gates.

## 7. Checkpointing alone does not make acknowledged work recoverable

Track independently: input received, durably recoverable input, native consumed input; output generated,
gateway accepted output, durably recoverable output, and client-heard output. Current native journal ACKs
confirm gateway acceptance, while replay is RAM-only. That is useful flow control, not crash durability.

First qualify restore at an exact frozen barrier where no later input has been acknowledged. If the
only snapshot predates accepted work that cannot be replayed, report explicit state loss. Do not quietly
restore the older history. Cross-gateway sequence/clock recovery needs durable frontiers and a single
authorized sequencer or reserved ranges; an in-memory counter cannot establish continuity after death.

For stronger ongoing crash continuity, decide how recoverable input/output is retained and for how long.
MVP policy prohibits raw user-media storage; silently adding a durable media journal would contradict
that. Options require an explicit privacy/continuity decision: encrypted short-retention replay with
customer consent, client-retained retransmission with verified IDs/frontiers, or a narrower guarantee
that declares loss outside durable barriers. State snapshots themselves remain content-sensitive even
when encrypted. Tool/external side effects require separate idempotency; tensor restoration cannot
promise exactly-once actions in external systems.

## 8. Heard-history proof must reach the actual model input

Keep generated, gateway-accepted and heard output separate. On interruption/recovery, apply the saved
heard prefix and explicitly cancel unheard continuation. Inspect the actual next model-input construction
and relevant private stage state through a test-only trusted hook. Compare its representation/digests
with a heard-only reference. Public `conversation.item.retrieve` proves only the public projection.

For deterministic tests, fix sampling/seed and compare all state components and next-step outputs where
the backend is deterministic. Define numerical/audio/quality tolerances in advance for nondeterministic
GPU paths; exact continuity must preserve the causal state even when bit-identical output is impossible.
Exercise no-heard, partially-heard, fully-heard, late/duplicate ACKs, cancelled speech and overlapping input.

## 9. Measure capacity before building a sophisticated scheduler

Instrument session-owned KV pages, live/reserved stage tensors, codec slots, host/pinned buffers and
shared engine allocations. Distinguish fixed budgets, shared pools and incremental session state;
whole-device memory alone cannot determine per-session reservation. Include temporary export/import
copies, restore overlap, graph/workspace peaks and headroom under failure/drain.

Measure workload drivers: context size, session age, input activity, speak/listen duty, camera/frame
load when supported, chunk cadence, burst correlation, concurrency, precision and hardware configuration.
Record provenance, sample counts, p50/p95/max, latency/quality failures and operating envelope. Context
growth must enforce that envelope or trigger an explicit supported memory policy/rejection; a p95
estimate is not a hard safety cap. Operator-approved measured profiles enter admission through a trusted
revisioned path. Never let a tenant set `Measured=true` or claim pause support.

Keep Shape A native batching inside the engine, with platform-reserved engine budgets and measured
session caps. Shape B gets process isolation with corresponding weight duplication costs. Preserve
strict <80% admission headroom until a deliberate measured policy change; no pause means dedicated/
non-packable. A passing checkpoint does not establish safe sharing or isolation between hostile tenants.
Start shared engines within one trusted tenant/deployment; use stronger isolation for untrusted tenants.

Compare dedicated, direct runtime, naive packing and our placement on identical revisions, hardware,
quality and latency. Count failed minutes and CPU/network/storage/idle/recovery costs. Gate B remains
at least 25% more useful session-minutes/GPU than both dedicated and naive packing at equal quality/SLO.

## 10. Scale the platform without creating global hot paths

The current `PythonRuntime.mu` holds a global runtime lock over blocking session operations. Replace
it with short registry locking plus per-execution lifecycle serialization before concurrent-host tests;
preserve rebind/input/receipt ordering and one-shot output ownership. Long snapshot streams get bounded
workers and a separate data-transfer channel so one large session does not freeze every other session.

Gateway/agent traffic currently performs synchronous per-event receipt work. Measure this at target
cadence, then consider cumulative contiguous receipts, bounded batches and backpressure while retaining
verified identity/order and distinct heard ACKs. Streaming media should not require a Postgres write per
chunk. Telemetry is asynchronous and bounded; billing/ownership correctness cannot depend on analytics
availability. Avoid per-session Prometheus labels; retain detailed traces in a TTL-controlled store.

For multiple hosts, add authoritative agent registration and restart-safe execution inventory, configured
production identities/tenant policies, short-lived session credentials, measured profile ingestion and
provider/container discovery. The current bundled CP's hard-coded dev model/host/profile is not that
deployment. Separate per-host admission, model/deployment budgets, tenant quotas and engine health.
Reconciliation uses indexed work queues, backoff/jitter and bounded scans; avoid a whole-fleet scan on
every session request. Keep transactions per-session/host and use CAS on relevant revisions.

Grow into independent regional serving groups with bounded capacity and failure scope. Each group
owns its agents, engine pools, routing and recovery budget; a regional service assigns new sessions to
groups. Pin active sessions and drain deliberately rather than load-balancing each media request to
another worker. Spread tenant/session concentration and checkpoint load; rate-limit recovery storms.
Do not split the modular control plane or shard Postgres before measured connection/query/lock limits
justify it. Test authority failover and expiry behavior before claiming HA.

Scale-out adds warm model capacity ahead of demand using measured startup time and forecast error.
Scale-in cordons hosts, stops new admission, drains or restores supported sessions, confirms native
absence, then releases the provider resource. Provider shutdown is not a routine session migration API.
Multi-region starts with regional pinning and explicit regional loss; cross-region state movement waits
for quantified transfer latency, egress, key residency and recovery value. Do not promise seamless global
mobility from a single-region restore test.

## 11. Build sequence and acceptance gates

These are dependency milestones, not delivery-date or spending promises. Each is a separate reviewable
change; complete the gate before broadening scope.

| Step | Concrete deliverable | Evidence required to advance |
|---|---|---|
| E0: reproducible engine candidate | Experimental patch manifest, exact base, capability version and explicit cleanup result | Patch application and CPU regressions; full engine runtime tests before an image is qualified |
| E1: complete owner inventory | Fields/owners/codecs for one pinned worker/deploy path | No unexplained mutable state; unknown owners make capture unsupported |
| E2: safe barrier and resume | Privileged operation state machine and all-stage watermarks | Concurrent ingress/stage completions/timers cannot cross the barrier; repeated/late/stale operations fence correctly |
| E3: export and staged import | Typed tensor streams, encrypted component storage, verified activation | Roundtrip, corruption/truncation/schema mismatch, old owner and crash-at-publication tests; no activation on partial state |
| E4: causal context and allocation | Private heard-context hook and allocator accounting at workload points | Heard-only reference matches; allocation ownership reconciles to engine budgets with shared costs explained |
| E5: integrated qualification path | Configured CP, real Postgres, mTLS agent, actual runner/engine, production profile policy and fault harness | Local protocol/fault checks pass; exact candidate image/deploy/SLOs fixed; offline gate allows the specific test |
| E6: GPU qualification | Short fail-fast validation, then full continuity/fault/memory checks and continuous single-session hour | Approved bounded compute only; no retries by default; all required gates on exact artifact, clean teardown and evidence |
| S1: one-engine density | Controlled concurrency/workload curve and model quality checks | Tail deadline/quality/memory pass per operating point; prove Gate B rather than assume batching helps |
| S2: several hosts | Placement/recovery/load tests, runtime-lock removal, restart-safe inventory and warm capacity | Host/agent/gateway failures plus recovery storms meet declared targets without capacity leaks or duplicate authority |
| S3: production pilots | Tenant isolation, cloud storage/key ops, metering/billing, deployment/rollback and incident drills | Pilot-specific SLOs and committed/paid traffic; customer value/economics demonstrated |
| S4: larger regional fleet | Bounded serving groups, tested authority HA, quotas and autoscaling | Load and failure evidence at target scale; second architecture validates reusable contracts |

GPU results are outcomes of E6, not circular prerequisites to running E6. Implemented operations and
runnable probes are prerequisites. Passing E6 seals only its declared Wave-2 runtime scope; S1/S2/S3
and all production operations do not become proven automatically.

Set per-workload targets before each load run: admitted concurrency/arrival rate, p95/p99 first-output
and chunk lateness, max media gap, restore/pause duration, allowed causal loss (zero for exact supported
barriers), memory bounds, recovery throughput and total cost/successful minute. Derive numeric targets
from pilot needs and measurements; original roadmap examples are not current promises.

## 12. Failure tests and stop conditions

Test old owners waking after pause, grant expiry mid-export/import, GPU/worker/agent loss, gateway
death after acceptance but before durable handoff, duplicate/reordered control, missing chunks, corrupt
state, stalled storage, host RAM/disk pressure, cleanup failure, native slot reuse, container restart and
simultaneous tenant recovery. Verify reservations, authority, playback, sequencing and billing together.

Stop expansion if complete state is not capturable, pause harms peer deadlines, restore is worse than
the declared cold-start alternative, density disappears at equal quality, maintenance becomes model-by-
model engine surgery, or customers will not pay. Report those results and revisit capability/product
scope explicitly. More fleet machinery cannot rescue a failed state or economics thesis.

## Source basis and current limits

Platform: [current status](../context/STATUS.md), [state workplan](../verification/engine-state-extension-workplan.md),
[run acceptance contract](../verification/wave2-run-contract.md), and the current `pkg/agent/python.go`,
`cmd/sema-cp/main.go`, `pkg/checkpoint/` and runner/adapter sources.

Engine: a fresh separate checkout of public v0.32.0 resolved to
`5917730a4b02aedb44d374173cdc1b10484ccd52`. The owner paths above were inspected at that revision:
[manager](https://github.com/vllm-project/vllm-omni/blob/5917730a4b02aedb44d374173cdc1b10484ccd52/vllm_omni/engine/duplex/session/manager.py),
[Stage 0](https://github.com/vllm-project/vllm-omni/blob/5917730a4b02aedb44d374173cdc1b10484ccd52/vllm_omni/model_executor/models/minicpmo_4_5/duplex/stage0.py),
[Talker](https://github.com/vllm-project/vllm-omni/blob/5917730a4b02aedb44d374173cdc1b10484ccd52/vllm_omni/model_executor/models/minicpmo_4_5/minicpmo_4_5_omni_tts.py),
[Code2Wav](https://github.com/vllm-project/vllm-omni/blob/5917730a4b02aedb44d374173cdc1b10484ccd52/vllm_omni/model_executor/models/minicpmo_4_5/minicpmo_4_5_code2wav.py).
The documented diffusion sleep/pause controls do not by themselves establish a per-session all-stage
duplex checkpoint: [pinned sleep-mode scope](https://github.com/vllm-project/vllm-omni/blob/5917730a4b02aedb44d374173cdc1b10484ccd52/docs/features/sleep_mode.md).
This source review is not a GPU runtime observation. Full state hooks, image build and qualification
remain unfinished; the first cleanup patch is deliberately narrower.
The complete patch series strengthens release proof beyond that initial patch; apply both patches.
