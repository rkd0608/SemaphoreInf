# ADR-104 — The provider adapter contract, generalized

Accepted, 2026-11-19 ([Plan 22](../plan/22-mvp-backend-and-providers.md) P22-B1; Plan 18
PROV-03, PROV-04, PROV-07). Builds on [ADR-082](0082-machine-provider-boundary.md),
[ADR-087](0087-provider-create-outcomes.md), [ADR-081](0081-prepared-worker-capabilities.md) and
[ADR-100](0100-one-control-plane-regional-edges.md).

## Context

EC2 is the only machine adapter, and its contract checks live in one EC2 test with an inline
fake. Nebius comes next (B3), and more providers after it. Three parts of today's boundary
still assume AWS: the conformance test is not reusable, a worker's route must be a private VPC
address, and a revision cannot say which providers or GPU types it accepts.

## Decision

**A conformance kit any adapter runs** (`pkg/provider/internal/conformance`). An adapter's test
package supplies a *recorded fake*: its provider's real request and reply shapes, held in
memory, with fault switches. The kit runs the same contract on every adapter:
- lifecycle: create, inspect by allocation, complete paged listing, direct inspection,
  idempotent terminate with independent terminal evidence, child cleanup (as before);
- **faults**: a create whose reply is lost after the provider made the machine (ambiguous,
  recovered by inspection, never created twice); a repeated create for the same allocation
  (one machine); definite refusals for capacity, quota and an invalid profile (typed, nothing
  created, ADR-087); a listing split across pages; machines of other clusters and untagged
  machines (never listed); a termination that is still in progress (not terminal until the
  provider says so); a child deletion that fails once (retried, then gone); an unknown
  reference (authoritative "not found").
- **identity**: the adapter's verifier accepts the fixture's genuine proof and returns a valid
  route for exactly that allocation; it refuses a proof for another allocation, a proof bound
  to another challenge, and an empty proof.

A new adapter is done with its contract when its fake passes the kit; the EC2 adapter passes it
with no change to adapter code.

**Route facts are provider-neutral.** `WorkerRoute` (formerly `WorkerPrivateRoute`) is a host,
an ingress port and an optional ICE UDP port, plus how the gateway reaches it:
- *private*: an address inside the platform's private network (EC2 in the VPC);
- *public*: a public unicast address whose ingress admits only the gateways, under the same
  mutual TLS bound to allocation and epoch (ADR-100; Nebius for the MVP).
A capability declares which one a profile offers (`private_network` or `gateway_only_ingress`);
prepared revisions require one of them. Either way the route comes from facts the verifier
observed independently, never from the worker's say-so.

**A revision lists what it allows.** An optional `placement` section in the app spec:
`{"providers": ["aws", "nebius"], "gpu_types": ["L4", "A10G", "L40S"]}`. Empty means any.
`gpu.type` stays the preferred type and must be one of `gpu_types` when both are set; the
count is exact. Before any reservation or intent, the controller refuses a profile whose
provider or GPU type the revision does not allow, as it already refuses an incompatible
transport (ADR-081). Specs without the section keep their digest.

Provider names in the spec are the platform's names (`aws`, `nebius`, `local`), declared by
each adapter, not its profile prefixes.

## Consequences

- B3 (Nebius) starts from a written contract and a kit; its review is "does the fake pass".
- A worker on a public address is allowed only for a profile that declares gateway-only
  ingress, and its route still comes from the verifier.
- Automatic placement across providers (later) chooses among profiles the revision allows.
