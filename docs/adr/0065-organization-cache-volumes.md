# ADR-065 — Organization cache volumes for dedicated workers

Status: proposed design (2026-11-14, user-approved direction "design it"); the provider-neutral
ledger and leasing are implemented locally. No EC2 resource has been created.

## Problem

The per-organization artifact file store ([verification](../verification/local-artifact-file-store.md))
links unchanged weights instead of downloading them again. It does nothing for dedicated
workers, because each prepared worker is a fresh VM for one revision and its store starts
empty. Every cold start downloads and hashes the whole bundle. For model weights that dominates
time to admittable.

## Decision

Keep a pool of **organization cache volumes**: block volumes that hold one organization's file
store and move between that organization's workers. A volume is leased to at most one
allocation at a time, is never leased across organizations, and returns to the pool only once
its previous worker is confirmed terminal and the volume confirmed detached.

### Why a volume pool and not snapshots

| | Volume pool (chosen) | Snapshot per organization |
| --- | --- | --- |
| Read speed on the next worker | Warm: blocks are local to EBS | Lazy: each block is fetched from S3 on first read, unless Fast Snapshot Restore is paid per snapshot per zone per hour |
| Freshness | Always the last worker's store | Only as fresh as the last snapshot |
| Extra steps | `AttachVolume` after launch | Snapshot creation (minutes), consistency, retention |
| Cost while idle | gp3 storage per volume | Snapshot storage (cheaper) |
| Zone | Bound to one zone | Restorable in any zone |

Every start hashes the whole bundle anyway, so a lazily restored volume would pay the S3 fetch
at verification. Snapshots remain the later answer for seeding a new zone.

### Ledger and lifecycle

`app_org_cache_volumes` (migration 0038) holds each volume:

- **Identity:** organization, cluster, zone, provider reference, size.
- **States:** `available`, `leased`, `releasing`, `quarantined`, `deleting`, `deleted`.
- **Lease:** the allocation it is leased to, and when.

Transitions:

1. **Lease at intent.** In the same transaction as the allocation intent, the allocator takes
   one `available` volume of the same organization and zone (`FOR UPDATE SKIP LOCKED`). If
   there is none and the organization is below its volume limit, it records a new `leased`
   row with no provider reference: the provider creates the volume with the instance. Otherwise
   the worker starts without a cache. The lease is part of the create request and its hash, so
   a retried or adopted create names the same volume.
2. **Create.** EC2: a new volume is a block device mapping in the same `RunInstances` call
   (encrypted gp3, `DeleteOnTermination=false`, tagged with the volume, cluster and
   organization). An existing volume is attached by the controller with `AttachVolume` once
   the instance exists. The user data names the expected volume ID. The worker waits up to a
   bound for the NVMe device whose serial is that volume ID and mounts it as the artifact
   store. A substituted device has the wrong serial and is not mounted. If the volume does not
   appear, the worker continues without a cache and reports it as a startup phase.
3. **Release.** When the allocation is terminal and its owned children are settled
   (CORE-05d), the lease moves to `releasing`. The provider must then observe the volume
   detached (`available` in EC2). Only that observation returns it to `available`. A volume
   observed attached elsewhere, missing, or tagged for another organization is `quarantined`
   and never leased again until an operator resolves it.
4. **Retention.** Volumes unused for a retention period (default 7 days), and all volumes of an
   organization being archived, move to `deleting` and are deleted. `deleted` is recorded only
   after the provider reports them gone.

### Trust and isolation

- Volumes never cross organizations: the lease query matches the organization, and a
  database constraint forbids leasing a volume to another organization's allocation.
- A previous worker of the same organization could have altered the volume. The file store
  already treats stored copies as untrusted. Each is linked and hashed in the staged bundle,
  re-downloaded on mismatch, and every bundle is verified at each start and recycle.
- Volumes are encrypted. Per-organization KMS keys come with CORE-02e KMS work. IAM for
  `AttachVolume` and `DeleteVolume` is limited to volumes tagged with the cluster.
- A cache volume is not an owned child of an allocation: child inventory must not delete it.
  It is reconciled through its own ledger.

### Limits and later work

- One zone per launch profile today, so the pool is per organization and zone.
- Container image layers are not cached yet. Image pre-pull at candidate warm or baked AMI
  layers are separate levers.
- Volume size is fixed at creation from the manifest size plus headroom. Growth uses
  `ModifyVolume` later.
- Concurrency per organization is bounded by its volume limit. Workers beyond it start
  without a cache.

## Verification plan

- Local, now: ledger constraints, leasing at intent (same organization only, one allocation per
  volume, `SKIP LOCKED` under concurrency), release only after confirmed detach, quarantine on
  wrong observations, request-hash binding, and child inventory leaving volumes alone. Use a
  local provider whose "volume" is a directory used as the worker's artifact root, with real
  compiled workers downloading from MinIO. The second worker of an organization should
  download nothing.
- Hosted, needs an approved run: `AttachVolume` timing, NVMe serial check, mount before
  preparation, and the time-to-admittable difference in the cold-start ledger.
