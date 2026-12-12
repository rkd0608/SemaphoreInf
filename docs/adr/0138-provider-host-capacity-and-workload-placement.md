# ADR-138: provider host capacity and workload placement

Status: accepted implementation direction, 2026-12-12 ET, following the user's explicit
request to continue Crusoe with its eight-H100 VM and design provider integration for varied
production customers. Extends ADR-082, ADR-131 and ADR-137. Runtime host sharing was not built or qualified by this decision; subsequent
[local runtime source](../verification/shared-host-runtime-20261212.md) does not establish
Linux/GPU production qualification. [Implementation and gates](../plan/35-provider-hosts-and-workload-allocations.md).

## Observed requirement

Crusoe's selected project catalog exposes `h100-80gb-sxm-ib.8x`: eight physical GPUs, not a
one-GPU VM. Its capacity API maps one VM to two project quota slices. Existing app placement
requires an exact GPU count, the allocation ledger binds a VM to an app revision, and the
prepared worker preflight/slot layout supports a single GPU. Changing only a provider profile
or an app's requested count would not implement eight-device execution or safe host sharing.

This is a machine/workload boundary issue for any provider with larger hosts. It is not a
reason to change an application's model, precision, session capacity, or requested resources.

## Decision

1. Provider adapters own whole-machine lifecycle and independent hardware, project, network
   and boot-image observations. Physical GPU count and provider quota units are distinct.
   Crusoe's `num_slices` and exact `quota_type` determine VM headroom; a GPU label or generic
   managed-inference quota cannot substitute. Identical repeated capacity rows are collapsed,
   never summed. Conflicting repeats refuse the observation.
2. Shared supply diagnostics may carry an optional physical-stock state. A fresh explicit
   denial refuses new creates. Unknown stock permits the existing bounded attempt only when
   every required account/image/quota/offering fact passes. Positive stock does not reserve
   capacity or prove the number of machines available. Old observations still expire; reads
   never release reservations or disable reconciliation.
3. Semafore owns workload placement independently of provider host shape. An app keeps its
   immutable resource/capability contract. Whole GPU UUIDs, CPU, memory, storage and ports must
   be reserved durably before dispatch. Host/assignment epochs fence late commands. No generic
   change from exact-count matching to `host count >= app count` in the existing VM allocator.
4. First shared-host implementation: multiple allocations for **one organization per host**,
   whole GPUs without oversubscription, keeping ADR-069 restrictions and per-allocation
   credentials. Cross-organization sharing remains disabled until a GPU-compatible sandbox
   and actual isolation/performance gates pass, as ADR-131 requires. Dedicated hosts remain
   supported. Same-organization packing is not a claim of isolation between unrelated tenants.
5. Host pooling must not depend on an engine snapshot succeeding. The user's latest instruction
   advances the necessary host/allocation boundary ahead of ADR-131's older ADR-127 go/no-go
   ordering. Snapshot restore, MIG, fractional GPUs, live migration, multi-host distributed
   engines and universal sandbox compatibility remain separate capabilities and proof gates.
6. An adapter stays disabled for launch/enrollment until independent immutable boot-image
   provenance, private networking and qualified worker behavior exist. A startup script's own
   hash, an operator assertion, or a current lookup of a mutable image tag is not proof of the
   image actually booted. No provider-specific enrollment exception is allowed.

## Production contract

Provider onboarding extends the machine adapter and its capability/qualification data. Model
or application onboarding supplies an ordinary container/spec and any required supported runtime
profile. Admission, tenant limits, artifact verification, routing, session lifecycle and metering
are shared. Unsupported resource topologies or capabilities are refused before resource creation.
This minimizes rework for supported workloads; it does not promise every possible workload or
hardware topology without future implementation and qualification.

Crusoe remains read-only integration source, not an enabled production provider. Quota, stock,
boot-image provenance and multi-device/shared-host runtime acceptance remain open. No paid
launch, permission change, automatic teardown or production capability follows from this ADR.

## Implementation refinement, 2026-12-12 ET

A host management identity is separate from every allocation identity. Controller epochs gate
writes and dispatch; healthy host/data-plane authority does not depend on a controller process
remaining alive. A newer same-ID controller explicitly adopts healthy durable ownership.
Host lease loss instead fences residents and quarantines retained resources.

Optional app `resources` binds total per-replica CPU milliunits, memory and disk to the immutable
revision. Omission preserves existing digests and explicit operator defaults. Unsupported
providers refuse requests rather than silently ignoring them. Two exclusive route ports,
per-allocation artifact storage and platform helper overhead are part of each reservation.
Whole-machine exposure and estimated idle share are reported separately from logical GPU quotas.
The first execution class retains default-deny networking and refuses unsupported transports,
filesystem quota backends and capabilities. Generic cold acquisition is implemented; concrete provider binding and proof remain
open gates; no self-reported hash can enable an unqualified provider.
