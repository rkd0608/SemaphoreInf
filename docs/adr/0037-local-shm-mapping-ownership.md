# ADR-037 — Track connector mappings through confirmed local close

Status: Experimental source implemented and CPU-tested, 2026-11-05. Local SHM mapping component
only; complete release, state recovery and GPU qualification remain open.

## Decision

POSIX unlink removes a name, not mappings already opened by a process. The pinned SHM read helper
also suppresses close errors. A real exported view reproduces a successful read with its mapping
still open. Name-cleanup receipts cannot stand in for mapping ownership.

Give each SharedMemoryConnector a bounded SharedMemoryOwnership registry. Reserve before construction
and retain the object before its initializer runs. Route allocation, replacement, read, unlink and
strict name probes through that registry. Expected missing/existing names clear their reservation
only if no descriptor, mmap or buffer was acquired. Partial construction and uncertain close outcomes
remain recorded and refuse confirmation. Do not retry an uncertain descriptor close: its number may
already have been reused.

The reviewed CPython POSIX SharedMemory.close releases its buffer, closes mmap, then closes the
descriptor. An exported view raises BufferError before descriptor close. Only this known failure
permits explicit retry after the view is released. No timeout, empty name ledger, garbage collection
or blanket reset manufactures a positive result. A 64-owner limit bounds retained mapping records.

Read into independent bytes, release the temporary view and close the mapping before deserializing
or reporting success. Key lookup opens one mapping after acquiring the writer lock; it no longer
opens an additional untracked sizing handle. Preserve existing replacement and key-only physical-size
semantics. Connector close stops new mapping opens, attempts retirement, and keeps failed mappings
and failed name cleanup visible; it is best effort and is not a complete concurrent shutdown ACK.

## Control boundary

An optional retire_local_shm_mappings request extends the paused native payload-idle utility through
the actual worker and runtime. Scheduler/request/page checks surround the worker RPC. The worker
requires settled output work and unchanged request/batch/intermediate/runner owners. The runtime
holds its existing payload-loop/publication fences while invoking the exact SHM connector's control.
Busy, unknown, disabled/no-connector and non-SHM mapping-control layouts refuse; constructor-disabled
payload ownership remains separately observable through the existing default control.

Native validation requires the exact nested mapping schema and scope. It rejects missing, malformed
or overclaiming results and rechecks scheduler ownership. The ordinary payload-idle call keeps its
existing behavior. A connector result is an instantaneous local observation; callers must retain the
external session barrier throughout any larger operation.

## Proof boundary

local_mappings_absent covers only this connector's tracked mappings. Other processes, other connector
instances, decoded heap/tensor payloads, FIFO wakeup descriptors, model/codec/batch/device state and
allocator reservations remain separate owners. FIFO descriptors are shared connector control
resources, not per-session media allocations. Names, peer-reader verification, complete absence and
admission flags remain false in this report. There is no zeroization or released-byte claim.

The independent whole-session verifier still defaults to false. It must compose receiver/sender/name
and mapping observations for every owner, reconcile uncertainty and verify model state before release.
The local macOS checks exercise real POSIX mappings with isolated Linux lockfile locations and byte
serialization. macOS rounds allocation sizes; key-only tests account for existing physical-size
semantics. Linux framing, deployed Python/dependency attestation, full upstream runtime and CUDA
behavior still need qualification. No shared-memory wire format or transfer default changes here.

See [CPU evidence](../verification/local-shm-mappings.md), patch 0011 and the
[closeout gates](../verification/wave2-closeout-checklist.md). No GPU, cloud action, upload, image build,
new reservation or upstream publication occurred.
