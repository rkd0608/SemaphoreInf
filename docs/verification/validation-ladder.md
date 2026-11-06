# Cheaper validation before full-model GPU runs

2026-11-06. The user asked to catch failures locally and avoid paying for one H100 run per fix.
This is a validation workflow, not a change to Wave-2 acceptance or an engine capability claim.

**Later result, same date:** the user requested a new cheaper-GPU attempt followed by H100 for
implemented work. The [A10 component gate](cuda-components-a10-20261106.json) now passes real CUDA
KV codec/attention, copies/events and private RNG checks. The earlier unscheduled L4 remains a failed
attempt, not a CUDA result. See the [new scope/evidence record](cheap-gpu-and-resident-baseline-20261106.md)
for the source-matched resident baseline and the boundaries that remain unqualified.

## What we learned

The development machine has an Apple M2 Pro GPU (16 cores, Metal) and working Docker Desktop
(Linux aarch64). The pinned engine is a Linux NVIDIA CUDA deployment. Apple GPU execution uses a
different backend; it cannot qualify CUDA streams, events, kernels, device memory or graph lifetimes.
The pinned engine image is not cached locally. An amd64 Docker image can provide CPU integration
checks through emulation, but still cannot supply an NVIDIA device on this Mac. No large image pull
or alternative-backend port was started.

For the local Linux CPU gate, run `bash infra/validation/local_native_cpu.sh` from the repository.
It freezes only the reviewed allowlisted bundle into a temporary build context, uses the pinned
amd64 engine image plus the existing decoder dependency pins, and runs imports/native RPC offline.
It requires Docker and the prepared verified engine source checkout (`SEMA_ENGINE_SOURCE` may override
the default `/tmp/semaphore-engine-v032-review`). The first build can download a large image and use
substantial disk/CPU; it was **prepared and shell-checked, not built or executed on this Mac**.
Apple-to-amd64 emulation can itself limit native CPU execution; a failure there must be distinguished
from the actual Linux x86 runtime. The identical CPU gate on Modal remains a cheap fallback.
The image has no credentials, host filesystem mount, weights volume or NVIDIA device in this mode.

The recent protocol import, expected-exception bridge, callable-RPC serialization and realistic
inventory-size failures should have been caught before full-model allocation. CPU testing itself
is not the problem: much of the suite executes AST-selected real methods against collaborator owners,
mocked device events and small fixtures. That is useful unit evidence but misses installed imports,
actual native wrappers, ordering between controls and model-created state. Test counts do not establish
coverage of these boundaries. A device fence also does not perform deferred Python host bookkeeping.

## Gates, ordered by cost

| Gate | Run where | Required evidence | Does not establish |
|---|---|---|---|
| Logic and faults | Local CPU | Selected-path state machine, partial updates, stale identities, uncertain receipts, blocked resume/publication, serialization/size bounds | Native package integration or CUDA behavior |
| Installed-runtime integration | Pinned Linux image, CPU only | Whole module imports, actual native exception/HTTP and MessagePack/WorkerWrapper paths; source attestation; realistic token counts and retained ownership | Device kernels, full model initialization or model semantics |
| Weights-free CUDA components | One short L4, or an existing Linux NVIDIA workstation | Real streams/events, pinned copies, private Philox generator and supported tensor/component operations | H100-specific behavior, loaded multimodal pipeline or complete recovery |
| Target model integration | Frozen model/profile on H100 | Quiesce → settle → capture → resident resume → new audio, then separately implemented restore/release paths | Hour-long stability or production scale |
| Final qualification | Target hardware, complete executable contract | All required lifecycle/history/release/profile/concurrency/continuous-session gates with explicit evidence | Universal model or arbitrary scale support |

Do not run all CPU cases on a GPU merely to obtain a larger count. Map each requirement to the cheapest
test that can observe it, then require hardware evidence for device-dependent behavior and complete
model composition. Keep small synthetic fixtures explicitly labelled. Tiny fixtures can exercise real
native methods without constructing the whole model; they cannot certify the missing controller.

## Implemented weights-free gate

[`cuda_components.py`](../../infra/validation/cuda_components.py) imports the complete installed native
model module, verifies the source overlay and uses the actual MessagePack/wrapper dispatch before any
GPU allocation. Its CUDA phase uses actual pinned host memory, non-default streams, CUDA events,
FP32/BF16 strided device/host round trips, native deferred-sample commit and native Philox-offset rewind.
The commit is bound to an explicit callback/state collaborator: no model, weights or scheduler is
constructed. Cases cover raw generation, boundary rewind, capped sampling, a foreign-session no-op,
saved binding restoration and repeated commit. Real event/callback failure reconciliation belongs
to the still-missing settlement provider, not this component smoke test.

Run its offline plan first:

```sh
infra/validation/.venv/bin/python infra/validation/cuda_components.py plan
```

The separate `run` mode requires configured environment credentials and recorded budget. It reserves
$0.10 once, stops if CPU preparation fails, allows at most one L4, blocks container network access,
mounts no weights volume, and imposes 120-second hard lifetimes on CPU and GPU containers. It uses
2 physical CPU cores and 8 GiB RAM per container. Cleanup failure blocks success and the next phase.
There are no retries or automatic hardware upgrades. The pinned cached decoder dependency layer is
reused; the image interpreter is preserved.

The first [attempt](cuda-components-20261106.json) passed installed native imports and RPC on CPU
in **15.494 seconds**. The L4 was not scheduled: a control-plane task lookup reported a scheduling
timeout, and the pending create was cancelled. Its queued container was explicitly terminated
(exit 137); a subsequent service listing returned no validation containers. **No CUDA cases executed.**
The full $0.10 compute reservation is retained, and actual billing is unverified. No retry or larger
GPU was launched. The updated launcher separately bounds placement to **60 seconds** and cleans
up uniquely tagged queued containers even if creation never returns a handle. These changes have
local timeout/cancellation checks; they have not had a further cloud attempt. Existing report paths
are refused before reservation, and default report names are unique so prior failures remain saved.

Local validation: **77 harness checks** and the **five existing deferred-commit CPU diagnostics** pass;
Ruff, shell syntax and diff checks pass. The 1,072-case engine suite was not rerun because production
engine code did not change. The new CUDA component cases remain hardware-unverified.

At [Modal's published rates](https://modal.com/pricing), checked 2026-11-06, L4 is $0.000222/second.
Using the higher nonpreemptible Sandbox CPU/RAM rates ($0.00003942/core/second and
$0.00000667/GiB/second), both containers at their full limits total approximately $0.0584 compute.
The $0.10 reservation is conservative; it is not a verified invoice or a claim about image-build,
storage or unrelated charges.

## Next selected-path work

Implement the [deferred host-sample settlement provider](deferred-host-sample-settlement.md), including
uncertain-generation poisoning and refusal to resume after partial failure. First test those failure
transitions locally, then run native imports/transport on the exact Linux CPU runtime. Extend the
tiny CUDA gate only for implemented device-dependent provider behavior. Allocate the full model only
after that known blocker is fixed and the earlier gates pass.

For full-model runs, group independent prepared checks into one bounded allocation. Put destructive
fault tests last. Reusing a model after uncertain state, hotpatching a running engine, or keeping a GPU
idle while writing fixes is not justified by the current missing release/reconciliation guarantees.

An existing Linux NVIDIA machine could run the same CUDA container locally, avoiding rental costs;
there is no need to buy one for the current component work. A small GPU cannot load the unchanged
profile that previously used roughly 59 GiB. NVIDIA
[Compute Sanitizer](https://docs.nvidia.com/compute-sanitizer/ComputeSanitizer/index.html) can later
inspect small real CUDA tests for memory, shared-memory race and synchronization faults; it requires
GPU execution and does not replace semantic lifecycle checks. No sanitizer run is claimed here.
