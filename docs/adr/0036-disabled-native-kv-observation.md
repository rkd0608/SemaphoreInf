# ADR-036 — Verify the disabled native KV-transfer case explicitly

Status: Experimental source implemented and CPU-tested, 2026-11-05. Disabled-mode component
observation only; complete cleanup, checkpoint/restore and hardware qualification remain open.

## Decision

The qualification path must distinguish native KV transfer from payload chunk transport. Stage
startup can inject connector routing metadata even when native KV send/receive/prefetch are off.
Do not require an empty configuration or initialize a lazy connector to inspect that distinction.

Add inspect_disabled_kv_transfer and private worker/native controls for the local V1 disabled case.
Both declared and effective send/receive/prefetch flags must be off; upstream KV-transfer configuration
is unsupported. AR requires the actual typed manager with its reviewed field schema and consistent
runner aliases. Generation must have no manager, matching its constructor. Required/partial owners,
enabled modes and unknown layouts refuse instead of being interpreted as empty.

Allow bounded primitive deployment/routing metadata, with limits on nesting, nodes, strings, integer
size and total string bytes. Never invoke opaque values, read device tensors or return configuration
contents. Require local TP1 topology; no connector, executor, future entries, copy stream, cached
topology or retained sender endpoint may remain. Failed/closed connector markers are not fresh absence.
Runtime callbacks must be absent or the exact expected static/bound methods on the observed runner;
unknown closures and callbacks bound to another owner refuse.

The worker checks payload/output idleness before and after observation and detects replaced aliases,
registries or configuration owners. The native utility requires an idle paused local stage, retired
selected scheduler/page ownership and empty scheduler requests; it validates the exact partial
scope/stage/rank/mode/count ACK and repeats scheduler checks. It performs no cancellation, cleanup,
resource creation, topology initialization, distributed collective or device query during observation.

## Proof boundary

native_kv_transfer_disabled_verified covers this disabled component only. Enabled native KV transfer
and prefetch need separate lifecycle/drain proof and remain unsupported here. An empty future map
does not establish that work ended: the pinned discard method can detach a still-running future.
The observation refuses a previously enabled prefetch owner even after its executor reference clears.

Payload connector internals, model/session/codec storage, batch/device aliases and whole-session
absence are separate owners. Their flags and admission eligibility remain false. The actual image
still needs the model KV caches preserved and captured by the real checkpoint/restore path.
Disabled inter-stage native KV transfer does not remove that state requirement. The image
and effective deployed configuration still need runtime attestation; CPU source tests do not qualify
that deployment. This adds no inference-path work, changes no transfer defaults and waives no run
contract requirement. It does not advertise another model, device or distributed layout as supported.

See [CPU evidence](../verification/disabled-native-kv.md) and patch 0010 in engine/. No image build,
GPU allocation, cloud action, source upload, new compute reservation or upstream publication occurred.
