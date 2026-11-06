# ADR-042 — Retire private Code2Wav encoder graphs at terminal close

Status: Experimental source implemented and CPU-tested, 2026-11-05. CUDA behavior and complete
session cleanup remain unqualified. This is terminal close, not checkpoint or reversible pause.

## Decision

Add `encoder_private_graph_lifetime`, false by default, to both Code2Wav `FlowEncoderGraphs`
construction paths. These wrappers already use separate shared-arena and exact-shape private pools.
Track ownership of shared graphs, exact-shape graphs and each exact slot's sentinel graph before
entering capture. Retain declared static capture resources through confirmed retirement. Guard
capture and execution against concurrent work, uncertain failure and terminal retirement. Nested
calls from the same owner thread are allowed; another thread refuses before entering the operation.
The private control requires NVIDIA CUDA; ROCm/NPU are outside its contract.

Failed warmup or interrupted capture leaves the private lifetime uncertain even if its public cache
is empty. Failed shared capture retains private graphs/static storage instead of erasing evidence.
The ordinary shared capture entry now also checks the existing failure latch before retrying; the
old entry point ignored that latch. Default graph capture behavior otherwise stays unchanged.

## Terminal retirement

The existing native/worker vocoder utility accepts an exact-boolean `retire_encoder_graphs` option.
The model deduplicates the shared/chunk encoder aliases and checks every configured wrapper's exact
private type before retiring any wrapper. Missing, legacy or unknown wrappers refuse. This operation
does not manufacture a disabled-component absence receipt when no wrapper exists.

The wrapper checks bounded typed shared/exact/sentinel layouts, stream identities, empty NPU owners
and equality between the complete graph registry and the installed caches. Active work refuses.
Synchronize, recheck idle owners and bindings, reset every graph, then recheck before clearing declared
graph/static/storage/held-table owners. Streams remain owned; no destruction receipt is issued.

Successful close permanently fences capture, replay and eager execution on this wrapper. Further
serving requires a rebuilt stage. This explicit policy avoids silently losing startup captures or
resuming with different latency after cache teardown. It does not implement automatic rewarm.
Synchronization/reset/late-owner uncertainty retains evidence and prohibits retry. Busy preconditions
before physical teardown may settle before an explicit retry. A failure in a second encoder can leave
the first terminally retired; no combined receipt is returned and stage reconciliation is required.

## Scope and validation

The receipt covers only these declared Flow encoder graph/static owners. Stream destruction,
allocator reservations, external aliases, other codec/model/batch/device/output/process owners and
worker-wide absence remain unverified. Admission eligibility stays false. The independent session
absence verifier and complete checkpoint/restore are still unimplemented.

The new guard and ownership retention can affect CPU overhead, memory and failure behavior. Qualify
actual capture/reset, memory headroom, cadence and quality against the exact image/configuration before
enabling it. CPU tests isolate CUDA calls and cannot qualify hardware. Full upstream runtime suites and
upstream submission gates have not run. No public contribution or dependency exception is implied.

This work follows the user's authorization to extend the private engine for the persistent-session
platform and finish prerequisites before requesting more GPU compute. No GPU, cloud call, image build,
source upload, new reservation, push or upstream publication occurred.

See [CPU evidence](../verification/encoder-graph-retirement.md), patch 0016 and the
[remaining Wave-2 gates](../verification/wave2-closeout-checklist.md).
