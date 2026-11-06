# ADR-040 — Give Whole-Euler graph groups explicit private lifetimes

Status: Experimental source implemented and CPU-tested, 2026-11-05. CUDA capture/reset is untested;
complete codec/session release, checkpoint/restore and GPU qualification remain open.

## Decision

Ordinary Whole-Euler flush retires the arena graph cache and arena storage. Its resident-slot graphs,
slot arena and attention pool have separate lifetimes. A complete idle cleanup operation must account
for both groups and refuse live resident handles. Clearing Python containers alone is insufficient:
captured graphs retain device addresses and capture-stream workspaces.

Add the opt-in cfm_private_graph_lifetime configuration, default false. The backend passes it to
WholeEulerCFMGraphWrapper. In this mode, arena and slot groups each own a private capture pool and
a capture stream created outside PyTorch's round-robin stream pool. The two groups remain separate
so ordinary arena growth/flush can retire its generation without resetting a live slot group's stream
workspace. Capture waits for the caller stream's inputs and joins it afterward. The existing shared
capture path remains unchanged when the flag is false. Private stream creation is lazy and uses the
existing fingerprinted encoder helper; streams stay owned for reuse after successful retirement.

## Retirement

The existing private V1 vocoder-retirement utility accepts an optional exact-boolean graph request.
After reference retirement and empty model/prefetch state, it retires warm setup indexes and requires
all resident attention handles to have returned naturally. A malformed, duplicate or incomplete free
slot ledger refuses. Live handles are never force-released.

The wrapper validates bounded cache/arena/entry layouts and private ownership, checks output idleness,
synchronizes, then rechecks bindings and slot ownership. It resets every graph across both private
groups before clearing graph/static/arena storage or dropping the unowned slot pool. It checks
idleness/slots again after reset. Fresh captures use new pool generations; the owned streams remain.
Worker/model and native scheduler/stage/rank/report checks surround the operation.

Uncertain private stream/capture/synchronization/reset outcomes poison the owner. Subsequent capture,
replay, precapture and retirement refuse; there is no automatic reset retry or eager fallback from
that state. Partial teardown retains references where possible and requires stage reconciliation/
restart. An arena hot-flush failure in private mode also poisons the owner. Busy/unknown preconditions
refuse before physical graph teardown rather than fabricating an empty owner.

## Boundaries and tradeoff

The result covers one private Whole-Euler wrapper's declared graph/arena/slot owners only. Other CFM,
HiFT and encoder graph owners, external aliases, model weights and allocator reservations remain
separate. Streams intentionally remain warm. All broader codec/worker/admission and allocator-release
flags stay false. This is not a checkpoint, zeroization or whole-session capacity-reuse proof.

Private pools/streams can change memory headroom and capture costs. The exact GPU image/configuration
must measure those costs and validate capture/reset/replay, quality and cadence before support is
claimed. The CPU tests isolate CUDA device/API/reset calls and cannot establish those hardware facts.
The flag is not enabled in the platform image or a paid-run plan. CPU counts and declaration ledgers
are regression evidence, not a completion percentage or production-seal criterion.

See [CPU evidence](../verification/private-codec-graph-retirement.md), patch 0014 and the
[remaining gates](../verification/wave2-closeout-checklist.md). Other codec/model/output/batch/device
owners, global cleanup composition, the independent verifier and complete state save/restore remain
unfinished. No GPU, image build, cloud action, source upload, new reservation or upstream publication
occurred.
