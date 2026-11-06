# ADR-016 — Engine state contracts required for full GPU qualification

Status: Required integration design; not implemented or GPU-qualified, 2026-11-04.

## Context

MiniCPM-o's pinned native duplex wire supports resident-session resume, playback ACKs and truncation.
It does not expose full state export/import or reversible generation pause. A transcript snapshot,
transport disconnect, process freeze or generation cancellation does not satisfy those contracts.
Device memory measurements do not reveal per-session allocator ownership inside preallocated pools.

## Required engine extension

Keep engine details inside a versioned binding; do not expose implementation-specific events to
clients or branch scheduler logic on model names. A new binding must advertise capabilities only
after the corresponding operation and conformance checks exist. Any engine patch requires a new
immutable source/image pin; the current unmodified image must not claim to include the extension.

1. **Quiesce/barrier.** Authenticated internal control identifies the exact native session and current
   platform lease. Stop accepting new units at an acknowledged safe boundary; settle every stage's
   in-flight work. Return an output watermark. Nothing beyond that watermark may emit until resume.
   Cancelled and paused must be distinct terminal/lifecycle states.
2. **Complete state inventory.** Include all participating stages' KV/state tensors and positions,
   model-specific streaming audio/codec state, RNG/sampling state, input buffers, pending continuation
   queues, native turn identity and canonical history/playback limits. Python metadata alone is not
   a checkpoint. Capture a versioned inventory that proves no required state was omitted.
3. **Export/import.** Export one coherent barrier state using manifest-last publication. Bind it to
   model/engine/profile/schema revisions, session and ownership generations, input/output watermarks
   and heard ledger. Import verifies every component/digest/revision before activation. Corrupt or
   incompatible state cannot silently cold-start; previous-manifest or declared loss is explicit.
4. **Resume.** Reconfirm directory authority, install the complete restored state and resume with
   monotone platform sequencing and the saved heard prefix. Old owners cannot reactivate snapshots.
   Resident-session reconnect and cross-process/host restore require separate evidence.
5. **Instrumentation.** Expose per-session allocator reservations and shared fixed allocations at
   controlled context/workload driver points. Record p50/p95/max and provenance; never infer engine
   capacity by subtracting two whole-device `nvidia-smi` readings alone.

## Merge and GPU gates

Before declaring pause/export support, run real continuation equivalence around the barrier,
checkpoint/restore roundtrips, corrupted components and schemas, old-owner rejection, crash between
blob and manifest, backpressure pause/resume and memory-pressure tests. Measure real checkpoint,
restore, cold-start and recompute costs (G2/G4/G5/G6/G7). Add internal context evidence that an unheard
suffix is absent from the next model input; a retrieved public projection alone cannot establish it.

The current adapter stays non-packable and checkpoint-disabled until these gates pass. A passing
single-session baseline does not waive the state contract, allocator or full conformance requirements.
