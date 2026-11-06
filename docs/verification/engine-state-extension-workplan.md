# Real-engine state extension workplan

2026-11-04. Source/interface assessment and proposed acceptance contract; **not implemented engine
capability, not a new supported wire API, and not permission to start GPU work**.

Implementation update: [ADR-028](../adr/0028-engine-state-foundation.md) and
[source/CPU evidence](engine-state-foundation.md) now cover bounded model/selected-worker inspection,
a native status query and an exclusive idle-turn barrier. E1/E2 remain partial; the complete state,
streaming pause, independent absence verifier and authenticated platform state path below remain open.

The user selected full-qualification prerequisites before another paid baseline, then authorized
experimental engine changes under [ADR-027](../adr/0027-experimental-engine-extension.md). Keep the
current binding checkpoint-disabled/non-packable. The concrete next build order and scaling design
are in [plan 09](../plan/09-engine-and-platform-scale.md). A private extension still needs actual complete
state operations and conformance; transcript-only checkpoints and FakeEngine passes cannot substitute.

## Source evidence and limit

The pinned public DuplexModelSessionState contract defines input/continuation flags and buffers:
committed audio ownership/consumption, context lock, pending create, continuation owner/count,
silence tasks and native submission/deadline clocks. It exposes clear/retain operations, not complete
stage export/import. The reviewed plugin SHA-256 matches the recorded capability audit:
72e5199d58ed0488fcdba5b8d733d32806eebdfd3420b0771b880ddd7de27af7.

The cached model plugin imports MiniCPMO45ServingSessionState and MiniCPMO45DataPlaneSession;
the data plane keeps request/turn state, audio offsets and terminal flags. ModelChannel coordinates
native prompt submission, continuation timing and consumption. Their existence shows that copying
public conversation items or the base plugin dataclass would omit important state. It does not prove
that every worker tensor/cache owner has been identified.

Additional cached-source review fingerprints (not fresh attestations of a newer upstream release):

| Reviewed source role | SHA-256 |
|---|---|
| MiniCPM-o model plugin | 2dee8ef4cc4c38dc2a3648cea1bad675d5281c851ec24c869f3fcc7253576711 |
| Model data plane | 2f3971e3a74078658df74e44eb2483802bf135f5df9c2f3824b1189affcbacb7 |
| Framework model channel | 4098d6e781504b1655e9852328cc301659af002471f2337d49e74d70441e85ee |

Primary interface: [exact pinned plugin source](https://github.com/vllm-project/vllm-omni/blob/5917730a4b02aedb44d374173cdc1b10484ccd52/vllm_omni/engine/duplex/plugin.py).
These notes describe inspected ownership boundaries. Uninspected stage/worker state remains a blocker.

## Required inventory and owner responsibilities

| Owner | Required coherent state | Evidence before support can be advertised |
|---|---|---|
| Session runner/manager | Native session/turn identity, accepted input cursor, pending units, mailbox, in-flight operation IDs, reservations, barriers | Every accepted unit accounted for exactly once around quiesce; no output beyond barrier |
| Model plugin/channel | Committed input and consume cursor, context-lock/continuation state, silence deadlines and task ownership | Timers restored as remaining durations against the new host clock; no stale task resumes |
| Every participating GPU stage | KV/cache tensors, positions, attention/stream state, sampling/RNG state and outstanding stage results | Versioned owner inventory and all-stage barrier; explicit tensor/metadata formats, no arbitrary pickle |
| Streaming audio/codec stages | Overlap/add windows, decoder/vocoder caches, latent buffers and pending continuation | Restored continuation meets predeclared fidelity/cadence criteria; Python metadata alone rejected |
| Data plane | Request/turn projection state, segment IDs, audio offsets, terminal/draining state | Platform output mapping remains monotone with no duplicated/lost accepted chunks |
| History/playback/native journal | Generated/accepted/heard watermarks, truncation/cancellation, pending receipts, confirmed native cursor | Private next-input context excludes the unheard suffix; public retrieved items alone insufficient |
| Platform recovery | Tenant/model/engine/profile/schema pins, epoch, snapshot generation, input/output clocks/cursors and encrypted component references | Authority reread at apply, all digests/components verified, no activation before full restore ACK |

## Dependency order

1. **Engine-owned barrier and inventory.** Obtain a documented/upstream operation that identifies the
   exact native session and current authorized generation, stops accepting work at a declared safe
   boundary, settles all stages and returns an output watermark plus complete component inventory.
   Cancellation and process freezing do not qualify. Missing components are unsupported, never empty.
2. **Versioned export/import and reversible resume.** The engine must expose bounded streaming/file
   descriptors for component bytes with revision/schema/digests. GPU snapshots can exceed the local
   small-message process limit and must not be encoded as giant JSON lines. Import into a staged unit
   with emissions disabled; verify every required component before activation. Resume must reconfirm
   authority. Failed import is torn down with confirmed native absence before capacity release.
3. **Platform apply/recovery integration.** Connect actual exports to encrypted manifest-last storage,
   preserve reservations during managed reassignment and serialize apply against ownership changes.
   Retain pending intent on uncertain outcomes. Without durable accepted-input/output replay, reject
   recovery from an older cursor rather than silently forgetting uncheckpointed work.
4. **Private heard-context inspection.** Add a test-only documented inspection of the actual next model
   input and stage state after interruption/truncation. Compare metadata/digests against a heard-only
   reference. Raw user content does not belong in telemetry or proof artifacts.
5. **Allocator instrumentation and real profile ingestion.** Expose session-owned reservations and
   shared fixed budgets at named workload driver points. Measure stage/codec memory too. Whole-device
   observations alone cannot certify incremental session allocation or safe packing.
6. **Integrated GPU qualification harness.** Use configured production CP policy/identities/profiles,
   actual Postgres authority, supervised separate agent/runner and the real model. Exercise corruption,
   schema mismatch, old owners, barrier continuation, worker loss, native slot release/reuse and the
   continuous hour. Define the workload, quality/fidelity tolerances and latency SLO before results.

Any engine source/image change requires a new immutable pin and matching conformance review before
paid qualification. The proposed operations above are design requirements; do not invent undocumented
client calls against the current image or advertise capabilities because interfaces were declared.

## Readiness conclusion

The platform-side native transport, event consumption and healthy release paths can be hardened now.
The complete state path requires an engine implementation/contract, not more Python serialization.
Until that dependency is supplied and integrated, keep the full seal gate blocked and do not allocate
GPU credit for an experiment that cannot exercise the required operations. No external proposal or
message has been sent as part of this workplan.
