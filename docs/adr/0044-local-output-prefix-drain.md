# ADR-044 — Confirm local output-prefix buffer release on the output thread

Status: Experimental source implemented and CPU-tested, 2026-11-05. Off by default; complete
session release, state recovery and integrated runtime/GPU qualification remain open.

## Ownership observed

The inherited output-socket loop keeps its last output/encoded-frame locals across the next blocking
queue wait. Its serializer-buffer reuse tracker covers the first multipart frame; ZeroMQ separately
holds zero-copy tensor/array frames. That is sufficient for the inherited header-reuse mechanism,
but cannot serve as independent proof that every output frame's local buffers have been released.
An empty scheduler or settled worker output registry does not cover this boundary.

## Decision

Add the exact boolean `stage_connector_config.extra.semaphore_output_prefix_drain`, default false.
The private mode owns its transport before the parent constructor starts the output thread. The
default delegates to the inherited loop. Private payload processing returns from a separate frame
before clearing its last item and starting another queue wait. Every client/coordinator multipart
frame has an individual tracker and remains explicitly owned until all local trackers complete.

The native `omni_confirm_output_prefix(request_ids)` utility checks the idle paused local scheduler/
page boundary, empty scheduler requests, enabled transport and live output thread. It returns a Future
without waiting on the core thread. A FIFO marker on the output queue waits for prior local sends,
checks encoder auxiliary buffers and drops retained reusable serialization buffers before completing.
The existing Future-aware utility dispatcher can then queue its reply, outside the confirmed prefix.

## Limits and failure behavior

The experimental mode bounds outstanding markers to 64, pending messages to 1,024, individual messages
to 4,096 frames, and declared pending frame bytes to 256 MiB. Socket sends time out after two seconds
per send. A marker waits at most two seconds for submitted trackers; this is not an end-to-end RPC
deadline. These limits change behavior under pressure and require workload/image qualification.

A known incomplete prefix returns no positive receipt and retains pending owners. After trackers settle,
an explicit later confirmation may succeed. Cancellation never grants completion or bypasses marker
registration bounds. Encoding/send/unknown-state failure retains uncertain active/pending owners,
fails waiting confirmations and signals native core failure. No fallback, automatic retry or in-process
uncertain-owner reset is introduced. Reconciliation is required before capacity-release claims.

## Evidence boundary

The receipt covers prior messages' local sender frames and ZeroMQ buffer use only. Queue-tail absence,
peer delivery, played/heard output, executor Future/callback/result owners, whole-worker absence and
admission eligibility remain false. No session cleanup verifier or checkpoint capability is enabled.
Retained serialized buffers are dropped, not zeroized; allocator reservations and external aliases
remain separate. Encoder callbacks and other producers are not a complete transitive owner inventory.

CPU checks execute the actual transport, actual local ZeroMQ trackers/sockets, real CPU tensors and
selected pinned encoder/tensor-data code. Full runtime startup, TCP/IPC deployment behavior, model
quality, overhead, backpressure/cadence and hardware qualification remain open. The CPU environment now
pins PyZMQ 27.2.0/libzmq 4.3.5. PyZMQ was installed from the local cache without a network download.
No new production library is required; the upstream engine already uses ZeroMQ.

See [verification](../verification/local-output-prefix.md) and patch 0018. This follows the authorized
private engine prerequisite work; no image, GPU, cloud action, source upload, new reservation, push or
upstream publication occurred.
