# Local organization cache volume ledger verification (ADR-065)

On 2026-11-14 the provider-neutral part of [ADR-065](../adr/0065-organization-cache-volumes.md)
passed locally on PostgreSQL 17.11 with an injected provider. No EC2 resource was created, and
the EC2 provider side is not built.

## What is built

- **Ledger:** [migration 0038](../../infra/migrations/0038_org_cache_volumes.sql)
  `app_org_cache_volumes`, with states `available`, `leased`, `releasing`, `quarantined`,
  `deleting` and `deleted`. Two constraints tie a lease to its allocation: `leased` and
  `releasing` exist exactly when an allocation is named, and an `available` volume always has a
  provider reference. A trigger refuses leasing a volume to an allocation of another
  organization or cluster. A unique allocation column allows at most one volume per worker.
- **Lease at intent** ([cache_volumes.go](../../pkg/directory/appdir/cache_volumes.go),
  [allocator](../../pkg/directory/appdir/allocator.go)). This happens under the organization
  fleet lock, in the intent transaction. The allocator takes the most recently released
  `available` volume of the same organization and zone (`FOR UPDATE SKIP LOCKED`). Otherwise it
  reserves a new one if the organization is below `CacheVolumesPerOrg`; quarantined volumes
  count toward that limit. Otherwise the worker gets none. The lease travels in
  `CreateRequest.CacheVolume` and is part of the request hash. It is omitted when absent, so
  hashes without a volume are unchanged.
- **Refused create:** nothing was attached, so an existing volume returns to the pool and a
  planned one is recorded as `deleted`.
- **Reconciliation:**
  - A running worker's new volume gets its provider reference recorded.
  - Once the allocation is terminated, failed or absent, the volume moves to `releasing`.
  - It returns to `available` only on a detached observation for the same organization.
  - Still attached: it stays out of the pool with a detail.
  - Another organization's tag, or missing after use: `quarantined`, never leased again.
  - Planned but never created: `deleted`.
- **Retention:** `available` volumes unused past `CacheVolumeRetention` (default 7 days) move to
  `deleting`. The provider deletes them, and they are recorded `deleted` only once the provider
  reports them absent.
- **Provider interface:** `CacheVolumeProvider` with `CacheVolumeZone`, `InspectCacheVolume` and
  `DeleteCacheVolume` (both find a volume by its platform ID tag). Cache volumes are off unless
  the provider implements it and `CacheVolumesPerOrg > 0`.

## Evidence

| Test | Result |
| --- | --- |
| `TestPgCacheVolumeLeasedAtIntentAndReturnedAfterConfirmedDetach`: new volume leased at intent and requested from the provider; second worker over the limit gets none; reference recorded while running; returned only after release and a confirmed detach; reused by the next worker with its reference | pass |
| `TestPgCacheVolumeReleaseNeedsTheRightObservation`: still attached stays `releasing`; another organization's tag quarantines; a quarantined volume is never leased and still counts | pass |
| `TestPgCacheVolumeLeaseEndsWithARefusedCreate`: planned volume dropped; existing volume back in the pool | pass |
| `TestPgCacheVolumeNeverCrossesOrganizations`: another organization's and another zone's available volumes are skipped; the trigger refuses a cross-organization lease | pass |
| `TestPgCacheVolumeRetention`: a fresh volume is kept; an expired one is deleted and recorded only after it is gone | pass |
| Existing prepared-fleet, allocator and acceptance tests | pass (job `cache-pg-2`) |
| Mutations (jobs `cache-mut-1` to `-5`, `-6b`): lease without the organization filter; attached counted as detached; releasing leases of running workers; ignoring the organization tag; retention ignoring the release time; the organization trigger disabled (survived at first because the test hit the unique-lease constraint before the trigger; caught after the test freed the lease) | caught |

The full `go test -race ./...` with PostgreSQL, MinIO, Docker and the compiled agent passed
(job `cache-full-race-1`, cleanup confirmed). `golangci-lint` reports nothing in the new and
touched files.

## Not built (next)

- **EC2 provider.** A new volume as a `RunInstances` block device mapping (encrypted gp3,
  `DeleteOnTermination=false`, tagged with the volume ID, cluster and organization, not with
  the allocation tag that child inventory deletes). `AttachVolume` for an existing volume once
  the instance exists. `DescribeVolumes` by tag for inspection, and `DeleteVolume`. IAM limited
  to cluster-tagged volumes.
- **Worker.** User data names the expected volume. The worker waits for the NVMe device whose
  serial is that volume ID, formats it only when blank, mounts it as the artifact root, and
  reports a missing volume as a startup phase.
- **Measurement.** Time to admittable with and without a warm volume, in the cold-start ledger.
  This needs an approved EC2 run.
- An archived organization's volumes are not yet deleted with the organization.
