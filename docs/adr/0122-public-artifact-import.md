# ADR-122 Public artifact import into the verified store

Status: proposed 2026-11-29 ET for Plan 28 D2. The local and versioned object-store preparation cores are
implemented, with placement copies checked by local fixtures. The authenticated job API and opt-in runner passed selected local PostgreSQL/race tests; hosted proof remains open.

## Decision

A public import is preparation, never a GPU-worker download instruction. The caller supplies
an ordinary artifact manifest (paths, sizes and SHA-256 hashes), one HTTPS URL per path and
a pinned source revision. URLs are not part of the manifest identity. The same verified bytes
from a local upload and a public import therefore identify the same bundle. Resolving model
repositories or mutable branches is a client/connector responsibility; this core fetches files.
The declared hashes, rather than a server's filename or ETag, authorize publication.

The preparation operator configures an explicit hostname allowlist, including required CDN
redirect destinations. Customer input cannot expand it. Only HTTPS on port 443 is supported.
Reject URL credentials, source queries and fragments. Disable environment proxies and automatic
content decompression. Validate every redirect, bound redirect count and elapsed time, and
resolve DNS at connection time. Reject a hostname if any answer is not public unicast; connect
to a validated numeric address while TLS still verifies the original hostname. Platform/private
addresses must additionally be excluded by the preparation service's egress policy. A public
address alone does not establish that it is outside the platform's trust boundary.

Stream at most the declared size plus one byte and verify exact size and hash before storing
an immutable file or publishing a manifest. No response body, source URL, redirect query or
raw network error enters exported diagnostics. Existing organization-scoped blobs may be reused
only after verification. Interrupted files are discarded; completed verified files can be reused
on retry. HTTP range resumption is deferred; retries never publish partial bundles.

## API boundary (implemented locally; hosted proof open)

Use an authenticated developer-authorized asynchronous preparation job under
`/v1/orgs/{org}/apps/{app}/artifact-imports`. Its request contains the canonical manifest,
pinned source revision and path-to-URL map. Return a job ID; status returns safe phase/outcome,
bytes fetched/reused and the artifact ID only after verification. Reuse existing app incarnation
fencing, storage quotas, bounded outstanding work, cancellation and artifact publication contracts.
An app deleted or replaced during preparation cannot receive a completion from the old job.
Do not expose the local core directly as a synchronous request handler.

The object-store adapter must use the existing upload/versioned-receipt publication path and
placement-copy eligibility checks (ADR-112), with no second artifact namespace. Private/local
uploads remain available. Private remote-source authentication requires a later explicit
connector contract; source secrets never belong in app specs or job evidence.

## Scope and proof

The code includes local-store and versioned object-store preparation primitives, not a deployed public-import feature.
Tests cover byte identity, retry/reuse, corruption, limits, URL/address refusals and tenant
separation without fetching the internet. Local fixtures cover shared object-store reuse and placement-copy compatibility. API lifecycle,
quota/cancel behavior and hosted selected-placement acceptance still gate Plan 28 slice 2.

## Local implementation details, 2026-11-29 ET

Migration 0079 stores import jobs before deployment. POST creates/idempotently finds a
job, GET reads safe status, DELETE requests cancellation. Four outstanding jobs and
16 GiB declared bytes per organization bound queued/running/cancelling work. A request
labels its source revision; verifying that label against an upstream repository still
belongs to the future resolver. File hashes authorize the bytes actually published.

The API runner is enabled only by an operator hostname list in
`SEMA_PUBLIC_ARTIFACT_HOSTS`. It executes one CPU preparation slot per process,
checks local scratch availability, renews a 30-second lease every five seconds and
cancels on renewal failure. Operators must reserve scratch per runner. Expired leases
can retry immutable publication, with at most five attempts and a two-hour job deadline.
Only the current unexpired lease may complete. Terminal jobs erase their source request.
Metadata pruning and cleanup of unpublished/orphan blobs remain open work.

App identity snapshots distinguish an unused name, a live incarnation and a retired
incarnation whose deletion/repository cleanup are complete. Creating/recreating the
app invalidates an older snapshot. A retired name may import before redeployment;
repository retirement remains mandatory. Publication is content-addressed preparation;
a cancelled/stale attempt can leave verified unreferenced bytes, but cannot complete
the current job or qualify an app revision. Job-status success is not deployment readiness.

## CLI and ordinary-upload integration, 2026-11-29 ET

`artifact-source.json` selects public import during normal deploy; otherwise local/private
uploads continue. It supplies explicit pinned file URLs or a model-repository/full-commit
Hub reference. The CLI still requires the artifact hashes/sizes in `app.json`; automatic
upstream metadata/manifest discovery is not implemented. CLI import/status/cancel operations
expose the job boundary and preserve it after interrupted waiting. Source URLs do not enter
deploy timing reports. Hosted source/CDN interoperability still needs qualification.

New ordinary object uploads now promote verified chunks into the same organization blob
layout as imports and placement copies. Offset reports let new manifests skip cached files.
This adds storage-side copying and leaves upload chunks until their retention cleanup; measure
that overhead before claiming economic benefit. Legacy completed layouts remain supported.
[Selected local evidence](../verification/plan28-cli-delivery-20261129.md).

## First retention policy, 2026-11-29 ET

Terminal job metadata is eligible for pruning after seven days; successful resubmission
refreshes it under a row lock. Expired queued/unleased jobs erase their source requests;
live leases are not treated as settled work. Redundant upload chunks become eligible
only after a known 24-hour-old blob-layout publication and revalidation of every referenced
canonical blob version. Shared blobs and consumer receipts are never deleted by this pass.
Legacy, unknown-age and unfinished uploads are retained. Metadata and object scanning
are bounded, so these ages are eligibility thresholds, not deletion-time SLOs.

A separate maintenance goroutine avoids occupying the preparation slot. It is enabled
with public imports, scans one 64-key source-bucket page per hour, prunes bounded job
batches and has a two-minute context. Both API background loops are joined on shutdown.
[Implementation and pending rehearsal](../verification/plan28-retention-20261129.md).

## Bundle limit update, 2026-12-10 ET

The observed Reality Quest bundle exceeds both the former 8 GiB manifest limit and
16 GiB pending-import allowance. The manifest now permits 32 GiB, with 64 GiB of
outstanding import work per organization (four-job count unchanged). This preserves
two maximum-size reservations. Exact byte verification, lease/deadline fencing and
scratch headroom remain required. [Contract and local evidence](../verification/artifact-limit-20261210.md).
