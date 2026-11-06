# ADR-019 - Managed Python process and local authenticated streaming

Status: Implemented and locally verified, 2026-11-04. Local integration only.

Move the existing bounded protobuf process transport into a neutral runnerlink package, retaining the
gateway compatibility name. Agent and gateway depend on shared contracts, not each other's packages.
Lease acknowledgement becomes an identity-bound ready handshake after Python adapter initialization.
Use an absolute local-host wall-clock expiry converted to a monotonic runner deadline so IPC delay
cannot extend the authority's lease. The Python entrypoint starts unarmed and only matching session,
runner and non-decreasing epoch may receive a bounded live lease. This remains a trusted local channel,
not production directory RPC or a cross-host clock contract.

A managed Python runtime owns children under agent lifetime, keeps failed/dead handles for stop/reap,
adopts existing live processes and never blindly restarts lost ACTIVE state. New processes require an
explicit absence verifier; the local executable permits only leases created after this runtime started.
Pre-existing unknown executions after restart require operator reconciliation. Receipt of a validated
ready reply is required before ACTIVE. Probe renewal updates child lease; no autonomous local extension.

The lifecycle handler authenticates realtime HTTP upgrades, resolves the tenant's public ID into internal
identity, requires ACTIVE status and injects the path only after authorization. Gateway pipes come from
the managed runtime. Stop/reap precedes reservation release. Development mode uses the actual Python
runner with FakeEngine; no real model/GPU performance or state checkpoint proof is implied.

Managed session resume remains explicitly unavailable: legacy gateway resume uses standalone TryBump,
which is forbidden for managed sessions. An integrated capacity-preserving ownership transaction and
runner rebind are separate work. No silent fallback to legacy ownership or cold restart is allowed.

After readiness, the controller heartbeats, rereads and publishes the renewed lease to the child
before marking ACTIVE; acknowledgement of a prior deadline cannot substitute for renewal propagation.

The temporary managed-resume prohibition in this milestone is superseded for local resident sessions
by [ADR-020](0020-managed-resident-resume.md). Standalone legacy ownership changes remain prohibited.
