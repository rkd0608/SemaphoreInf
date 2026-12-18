# ADR-131 — Shared worker hosts, a warm host pool and tenant isolation

Status — direction accepted by the user, 2026-12-05 ET ([Plan 31](../plan/31-scale-and-robustness.md)
M4). Not built. Changes ADR-061's "one allocation is one container with one contained agent" and
the current one-VM-per-allocation provisioning. Starts after ADR-127's go/no-go.

**Amended by [ADR-153](0153-modal-level-cold-start.md) (user, 2026-12-18).**
- The warm host pool is required for the cold-start targets, not a fallback if snapshots fail.
- It follows the startup-cache work and ADR-127's spike verdict; it no longer waits for snapshots to succeed.
- Placement prefers a host holding the snapshot, then one holding the files, then a new VM.
- The isolation gates below are unchanged.

2026-12-12 update: the user explicitly authorized proper Crusoe eight-H100 integration for
production customers. [ADR-138](0138-provider-host-capacity-and-workload-placement.md) advances
the necessary host/whole-GPU assignment boundary ahead of the older snapshot ordering and
defines the same-organization first path. Shared-host runtime is still not built/qualified;
cross-organization sandbox and performance gates below remain mandatory before that capability.

2026-12-14 ordering update: the user explicitly brought the bounded same-organization warm-host
comparison forward into [Plan31 M3](../plan/31-scale-and-robustness.md#early-warm-host-comparison-user-decision-december14),
without waiting for ADR127's snapshot verdict. It uses the existing runtime and Plan35 host
boundary. Broader warm-pool rollout, cross-organization isolation and snapshot restore retain
their own gates; no provider/GPU qualification or paid launch follows from this decision.

## Context

Every allocation gets its own worker VM. A cold start therefore includes VM boot and enrollment
(CPU pilot: controller launch p50 45 s; bursts waited 40–68 s). A VM per allocation also wastes
GPUs whenever an app needs less than a whole machine, and it keeps us from restoring snapshots
onto hosts that are already up.

## Decision

1. **Hosts and allocations separate.** A host is an enrolled VM with its agent, GPUs, image cache
   and snapshot store. An allocation is a container placed on a host's free GPUs. Provider
   adapters (ADR-104) create hosts; the allocator places allocations onto hosts.
2. **A warm host pool per placement**, sized from Plan 28 R3 curves and an arrival-rate model,
   with idle retirement after cooldown. Scale-up first restores onto a warm host, then creates a
   new host.
3. **Isolation when tenants share a host:**
   - a sandboxed runtime (gVisor or Kata) for customer containers; plain runc only for hosts
     dedicated to one org;
   - whole GPUs per allocation by default; MIG partitions where the GPU and app support them;
   - CPU, memory, disk and network limits per allocation (ADR-069), and default-deny egress
     (Plan 27);
   - per-allocation mTLS identity unchanged (ADR-002 epochs).
4. **Dedicated hosts remain available** per org for customers who require them.

## Gates

- Cold start on a warm host meets Plan 31 §3 (p95 ≤30 s for a 7–8B voice model, proposed).
- Cross-tenant isolation tests (filesystem, process, network, GPU memory) run in CI and pass.
- One tenant's TTFT and cadence are measured while another tenant runs at full load on the same
  host; the difference is reported and bounded.

## Consequences

- The sandbox choice affects GPU support and overhead; it is chosen by measurement on the
  selected GPU class.
- Placement grows a bin-packing step per host; fairness rules (ADR-071) apply per host.
- Host failure now affects several allocations; ADR-128 quarantine and ADR-126 rerouting cover it.
