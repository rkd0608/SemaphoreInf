# ADR-028 — Bounded state diagnostics and a dedicated native turn barrier

Status: Experimental source implemented, 2026-11-04. CPU verification only; no candidate image, GPU
qualification, complete checkpoint capability or full Wave-2 seal.

## Decision

Implement the first engine-state primitives within the private extension authorized by ADR-027.
Keep them behind trusted Python/native control, separate from the public realtime client vocabulary.
Retain explicit missing-owner/capability failures rather than interpreting empty state as support.

The pinned patch series implements a bounded, content-free state graph for reviewed MiniCPM-o owners
and selected worker CachedRequestState/intermediate/RNG owners. Preserve tensor alias metadata without
copying or synchronizing device contents. Refuse unreviewed fields/types and excessive graph/report
sizes. Report referenced storage capacity, never advertise it as per-session allocator reservation.
Model and worker reports can share storage and must not be added as independent reservations.

A native coordinator provides an initial **dedicated idle-turn** boundary. Require one frontend,
max_sessions=1, local single-replica LLM stages with TP1/PP1/DP1, no unrelated requests and no unfinished
session work. Preserve resident state using acknowledged keep-mode scheduler pause with cache clearing
disabled. Gate new input before dispatch, verify the idle boundary again after all stage ACKs and fence
late output. An uncertain result keeps the gate held. Operation identity and state generation make
retries idempotent; completed IDs cannot silently create a new pause. Matching resume is separate from
attachment reconnect. Reconnect cannot change a generation while a barrier owns the deployment.

Read-only barrier query does not contact workers, so a failed worker does not prevent inspection of
the last native control state. This is volatile process state, not a durable operation registry.

## Authority and cursor domains

Native attachment/lease generation is not Postgres lease_epoch. Native model-output acceptance count
is not server_event_seq or the frontend's durable/heard frontier. Validate exact native generation and
expiry around operations; query/inspection cannot renew authority. The platform must still wrap these
primitives with authenticated execution grants, instance identity, directory fencing and durable intents.
No public client receives arbitrary engine administration access.

## Stronger resource release

Source review showed native transfer release is queued as best effort, including shared-memory reclaim
on a save thread. Completed logical cleanup is insufficient to prove worker/transfer absence.

Superseding the cleanup-only sufficiency statement in ADR-027, require an independent literal-true
verification result before native admission release. The production verifier currently defaults to false.
Explicit close, started-open rollback and request-triggered cleanup share that rule. Retain the runner
teardown task and native barrier with pending cleanup; failed/incomplete teardown cannot be forgotten
by a reaper retry. Reopen paused stages before returning admission. Failed reopen retains reservation
and gate. A later successful retry cannot rewrite an already emitted negative terminal into proof.

Shutdown clearing process-local bookkeeping is not an absence ACK and cannot release platform capacity.
The platform continues to require matching resources_released=true plus its own runner-stop checks.
No current unpatched image satisfies this extension, and no new image pin is selected here.

## Acceptance and consequences

See [source evidence](../verification/engine-state-foundation.md) and the exact
[patch manifest](../../engine/manifest.json). E1 owner inventory and E2 general barrier/resume remain
partial. Scheduler KV ownership, shared codec slots, private context, journal frontiers, independent
absence verification, typed export/staged import and authenticated platform wiring remain required.
The source primitive does not unlock packing, checkpointing, migration, GPU spending or production use.
Full upstream runtime tests and exact-image GPU/fault/soak qualification are still required.
