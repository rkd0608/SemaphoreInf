# Final bounded resident comparison — 2026-11-06

The user requested committing the existing checkout and continuing the latest handoff. Commit
`6bcaace` records that prior implementation and evidence. They subsequently supplied transient
Modal authentication and explicitly approved proceeding after the exact allowlisted source upload
to their Modal workspace was described. Credentials are not persisted in the repository.

## Accounting admission

`checkpoint.py --probe-fix-lifetime-proof` now implements a locked single claim for the locally
reproduced native playback-wrapper correction. It requires the two immutable failed-report hashes,
matching engine manifest/profile/extension/scenario/hardware, terminated containers, the exact
unpaused control failure and the original retained GPU reservation. It refuses changed reports,
unknown filesystem lifetime bounds, missing cleanup, a consumed claim and insufficient budget.

The [lifecycle proof](probe-fix-lifetime-20261106.json) records review of the launcher committed in
`6bcaace`: the sequential loop writes its initial report after CPU termination and before GPU
creation, then writes the GPU/final report only after `terminate(wait=True)` returns. The original
filesystem birth/mtime and immutable hashes still match in this checkout. These causal windows bound
the earlier two physical GPU allocations by 200 and 400 seconds conservatively. The last allocation
has a 600-second container lifetime; their aggregate remains at most the retained 1200 seconds.
Copying the reports onto a different filesystem does not establish this proof; the guard fails closed.

CPU preparation is limited to 240 seconds, with only a new $0.10 CPU reservation. Outer execution
limits are CPU210/GPU540, leaving cleanup headroom. Historical failures and authorization records
remain intact. The adjusted three-slot physical count does not increase the dollar cap. The ledger
now reserves **$54.876661**, below **$54.893328**, with **no further GPU attempt** in this continuation.
These are conservative compute envelopes; actual billing remains unverified.

## Verification

All 145 validation tests passed before launch, including claim races, exact failure/report binding,
source/profile restrictions, cleanup refusal, budget rejection and CPU-first launch/cleanup behavior.
Two additional outer-deadline checks pass after launch; all **147 validation tests** and all 18
focused guard tests pass. Ruff lint/format and the whitespace diff check pass.
No engine runtime, manifest, profile or capability flag changed.

The actual-image CPU preparation **passed**. Source/dependency hashes, native RPC/HTTP integration,
fresh-process imports, actual native append counters and the actual native serialized playback
confirmation canary passed. Instrumentation import took **33.582 seconds**, with the expected slow
import diagnostic emitted. The CPU container confirmed termination before GPU creation.

The final H100 comparison **passed**, recorded unchanged in
[`gpu-resume-comparison-20261106d.json`](gpu-resume-comparison-20261106d.json).

| Evidence | Unpaused control | Keep-pause/resume treatment |
|---|---|---|
| Fresh engine startup | 182.200 seconds | 173.167 seconds |
| Follow-up completed audio | 151,680 bytes; one new completed response | 151,680 bytes; one new completed response |
| Confirmed simulated playback | 3,160 milliseconds | 3,160 milliseconds |
| Native input frontier | 8 → 15 | 8 → 15 |
| Native accepted-output frontier | 36 → 51 | 35 → 50 |
| Native turn epoch / lease generation | 1 / 1 throughout | 1 / 1 throughout |
| Engine stopped / fresh-process cleanup confirmed | Yes / yes | Yes / yes |
| Assigned-device memory before/after | 4 / 4 MiB | 4 / 4 MiB |

The treatment has successful native keep-pause and resume receipts with state generation 1 and
the same operation identity; its subsequent query observes fresh advancing counters in the same
native session/lease/turn epoch. Each arm uses a separate native session and fresh engine process.
Preparatory completed turns also passed. Both CPU and GPU containers confirmed termination.
Earlier failed reports and their original filesystem/hash anchors still verify unchanged.

The raw nested general-purpose serving probe retains `pass: false` and
`native_close_unconfirmed:RuntimeError`; native session release remains explicitly **unverified**.
The outer resident-comparison status applies the pre-existing narrow acceptance criteria for fresh
completed audio, confirmed simulated playback, native advancement and process/container cleanup.
No failed raw field was relabeled, no native release claim was promoted, and waveform equality was
not an acceptance criterion. Process retirement and return to baseline device memory do not prove
native session-release semantics in a surviving engine.

## Evidence limits and remaining path

This passing pair establishes only the tested productive resident continuation. It does not
establish complete checkpoint recovery, native release, concurrent serving or Wave-2 closeout.
The concrete capture blocker remains the owning-worker
[deferred host-sample settlement provider](deferred-host-sample-settlement.md), with explicit
uncertainty/poisoning and resume fencing before read-only capture. Coordinated all-stage restore,
private heard-context verification, release/memory/admission qualification and the continuous hour
remain open. No additional hardware capture attempt is admitted by this record.
