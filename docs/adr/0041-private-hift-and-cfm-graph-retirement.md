# ADR-041 — Own HiFT and CFM-step graph generations through retirement

Status: Experimental source implemented and CPU-tested, 2026-11-05. Actual CUDA behavior,
encoder retirement, complete session cleanup and checkpoint/restore remain unqualified.

## Decision

Extend the private engine with independent `hift_private_graph_lifetime` and
`cfm_step_private_graph_lifetime` configuration, both false by default. These are separate from
the existing Whole-Euler option. A common `PrivateGraphLifetime` owns each wrapper's CUDA stream,
pool generation and bounded registry of captured or partially captured graphs.

Reserve active warmup before creating its stream; warm kernels on the eventual capture stream.
Register each graph before entering capture. Capture failures, including post-capture priming failures,
remain uncertain and block reuse. Private CFM capture failures cannot silently switch to eager mode.
The default shared graph path remains supported; private controls refuse that ownership mode.

## Retirement contract

An explicit idle operation requires the complete graph registry to equal the wrapper cache, bounded
typed layouts and stable owner bindings. HiFT's graph table and five static buffer tables must agree.
The CFM-step cache must hold complete entries. After synchronization and renewed idle/identity checks,
reset every graph before dropping any declared static owner. Successful retirement drops the pool
generation; the stream remains owned and warm. Future capture creates a fresh pool generation.

Busy preconditions refuse before teardown. Uncertain warmup/capture/synchronization/reset/clear outcomes
block reuse until stage reconciliation. An uninstalled graph or failed warmup cannot produce a positive
empty-cache receipt. Automatic reset retries are prohibited. This is a component operation under the
exclusive model barrier, not a general concurrent scheduler protocol.

The existing native/worker vocoder utility gains an exact-boolean `retire_auxiliary_graphs` option.
The model requires both exact private wrapper/lifetime types before retiring either member. Existing
model/output/payload/device/scheduler checks surround the call. Physical failure in the second member
can leave the pair partially retired; no positive pair receipt is returned then. Valid receipts cover
only HiFT/CFM-step declared graph/static owners and explicitly deny encoder, allocator, worker-wide
absence and admission eligibility. CFM private cache growth uses the same retirement machinery.

## Remaining boundaries

Encoder shared-arena graphs, exact-shape graphs and slot sentinel graphs still need their own complete
retirement and rewarm policy. Native CUDA stream workspace/destruction, external aliases, other model/
batch/device/output owners and global cleanup composition remain separate. The independent absence
verifier still defaults false. No complete checkpoint, reversible streaming pause or state restore is
added. Owner ledger declarations remain unresolved for transitive ownership and active-state capture.

Private pools and streams may change memory headroom and capture costs. Qualify actual capture/reset/
recapture, memory, quality and cadence on the exact integrated image before enabling these options.
CPU tests isolate CUDA calls and cannot establish GPU behavior. No image, GPU, cloud call, source
upload, compute reservation or upstream publication is authorized by this decision.

See [reproducible CPU evidence](../verification/auxiliary-codec-graph-retirement.md), patch 0015 and
the [remaining Wave-2 gates](../verification/wave2-closeout-checklist.md).
