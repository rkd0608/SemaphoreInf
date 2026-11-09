# Container-entry path and B5 preparation — 2026-11-08

**Subsequent local build:** [executable launcher/probe preflight](app-launcher-preflight.md)
completes the implementation tasks marked open below. Actual provider/GPU checks
and fresh approval remain pending.

## Runtime boundary selected

The existing B2–B4 container pool assumes an operator-owned Docker host. The
available validation provider documents Docker-in-Docker on its VM runtime, while
GPU Sandboxes support gVisor only. We therefore cannot treat a GPU Sandbox as a
Docker host. Instead, the provider creates the actual pinned app image and our
agent runs as an entry process inside that already-owned container. This follows
the provider's supported image/command/exec interfaces, not a nested Docker setup.
[Runtime guide](https://modal.com/docs/guide/sandboxes),
[Sandbox API](https://modal.com/docs/sdk/py/latest/Sandbox).
The installed SDK inspected locally is 1.6.3; no account or provider API was contacted.

This is an execution adapter under ADR-056, with no model or engine branches in
platform code. It does not replace the local Docker pool or claim provider-level
warm-pool scaling. The new `sema-app contained-gateway` path owns one app process
inside one already-allocated outer container, starts it immediately, and requires
`max_replicas=1`. The original app command, image, port, capacity, session timeouts,
recycle policy and base gateway are retained. No GPU-capable development bypass
was added; `--dev-command` remains CPU-only.

## Split ownership

`ContainerReceipt` comes from the trusted outer launcher after container creation.
It binds run/container IDs, the pinned image and a digest of the validated,
defaulted app spec. Mismatched image/spec receipts refuse startup. The digest is
independent of JSON formatting and omitted default values; command changes alter it.
The receipt is an operator assertion, **not cryptographic self-attestation**.
The entry process cannot establish its own image provenance or terminate its
outer container; those remain the launcher's obligations.

Inside, the existing supervisor handles process-group stop, GPU idle-baseline
confirmation, healthy restart and final process cleanup. The outer launcher must
separately record provider status and confirm container termination. Neither
receipt substitutes for the other. Model/native session state cleanup is not
claimed by process restart or container termination.

## Actual CPU image proof

[The final local result](cpu-container-entry-20261108c.json) passed:

- Docker inspected and created the cached digest-pinned Python image; the outer
  image ID and requested digest were checked before supplying the receipt.
- A static Linux/arm64 `sema-app` binary ran inside that image, with no Docker
  invocation inside the container and no package/runner adapter.
- Two gateway sessions echoed opaque text/binary bytes. Automatic recycling made
  a fresh app instance after each close, and two session usage records were stored.
- The entry process exited successfully and the app stopped serving **while the
  outer container was still alive**. The outer launcher then removed it and
  confirmed absence. Credentials were random process-environment values only.

The [first failure](cpu-container-entry-20261108.json) retained too little probe
stderr. The [diagnostic attempt](cpu-container-entry-20261108b.json) identified the
probe's incorrect assumption that a message occupies one WebSocket frame. The
client now reassembles streamed fragments and still checks complete-message type
and bytes exactly. A regression reproduces that fragmented-message case. All
attempts removed their owned outer containers; no GPU or cloud resource was used.
The failing reports are preserved rather than overwritten.

## Qwen proof contract and offline plan

[The workload artifact](../../apps/probes/qwen3_omni_voice.json) comes from the exact
upstream `qwen3_turn.js` at engine commit `5917730a…`; its source hash was checked
against the base Git object, not just the patched working tree. The upstream
client requires 24 kHz PCM. The retained speech fixture is 16 kHz, so the CPU
prepare phase must decode, resample and hash the actual 24 kHz wire data. The
contract uses upstream client-commit turn mode (`duplex=0`, explicit commit and
response creation). This tests voice serving/restart reuse, **not** full-duplex
VAD, interruptions, continuity or performance qualification.

[The offline plan](qwen-app-proof-plan-20261108.json) pins the app spec, native
workload contract, Linux/amd64 binary and source hashes. It proposes one CPU
prepare allocation capped at 1,800 s and one exact 2×H100 allocation capped at
4,200 s, with no retries. The first naturally completed response ends by client
close, triggering automatic recycle; a second fresh completed response ends via
gateway shutdown so a third engine need not load. Exact GPU UUIDs/baselines,
restart readiness, usage and outer termination must all be evidenced.

The proposed compute envelope is **$21.333333**, taking cumulative reservations
from **$150.143333** to **$171.476666** only if separately authorized later. It
includes CPU/memory in both phases. Conservative rates are $3/h for 8 physical
cores plus 64 GiB and $7/h per H100; the checked public Sandbox CPU/memory rates
are higher than standard function rates, so the old package-run cost formula is
not copied. Storage/egress are outside this compute envelope. This is a proposal,
not a reservation, invoice or billing measurement.
[Pricing checked 2026-11-08](https://modal.com/pricing).

The plan deliberately has `launch_ready: false`. **The outer provider launcher and
native voice-probe orchestration still need implementation and tests.** The
exact-image CPU canary, model download and resampled wire-input artifact have not
run on the provider. Local Docker/arm64 success does not prove the provider's
Linux/amd64 image, GPU behavior, Qwen startup or voice output. No run approval is
being requested or inferred from this preparation, and no allowance or existing
single-use authorization was renewed/claimed.

## Verification

Passed full `go test -race ./...`, `go vet ./...`, focused Python probe/planner
checks and affected Python lint/format checks. The native receipt constructor
also refuses image/spec/allocation mismatches; GPU declaration tests construct
plans only and never sample/launch hardware. The planner has no cloud-launch
operation, retains normal Go checksum verification, disables module downloads
for validation, verifies CPU evidence and reads the budget without changing it.
A static Linux/amd64 binary was built locally for the proposed plan; the actual
container proof used the local image's arm64 architecture.

Next: wire one bounded outer-provider lifecycle and the native voice client using
this exact app/probe contract, test failure cleanup without cloud launches, and
refresh the plan hashes. Only then request explicit run approval with a fresh
single-use authorization, allowance entry, resource registry and process-only
credentials. MiniCPM-o work remains paused.
