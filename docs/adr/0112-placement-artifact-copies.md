# ADR-112 Placement-scoped artifact copies

Status: proposed 2026-11-20 for P22-B4 (design accepted for implementation). Built locally:
the copy record (0067), the S3-compatible bundle copy (`ObjectStore.CopyBundle`,
`BundlePlacementStore`) and the fleet's copy-before-first-worker step with catalog `artifacts`
stores, and worker grants signed by the placement's store (allocations record their catalog
placement, migration 0068), and the readiness check of the image a worker's container runs
(migration 0069), and image mirroring into a placement registry under the same digest, handed
to workers as a pull reference (pkg/imagemirror, migration 0070). Worker pull credentials for a
placement registry are done for Nebius (the VM's attached service account token, read per pull),
and the user chose per-placement copies as the long-term layout on 2026-11-20. Cleanup of retired
revisions' copies is built (migration 0071), and files are stored once per organization per
placement as content-addressed blobs, so a new revision copies only changed files. Open: the
live Nebius run.

## Context

A revision's verified artifact bundle lives in the platform's object store (S3 in staging, MinIO
locally). The current grant path signs that store's URLs, so every worker — including one running
on Nebius — needs credentials or network reach for the AWS-side store. P22-B4 requires that at
prepare time the exact image digest and weight bundle are copied once to each placement the
revision allows, so a Nebius worker uses Nebius Container Registry and object storage and never
holds AWS credentials, and the digest it runs equals the revision's.

## Decision

1. **A placement is a catalog profile**, not a cloud the customer picks (ADR-106/ADR-082). The
   revision's `placement.providers` (ADR-104) names the providers it allows; each matching
   catalog placement is a copy target.

2. **Preparation owns the copy.** (Amended 2026-11-20 while building: the fleet controller runs
   it, because only the controller holds the provider catalog. Before the first worker on a
   placement with its own store, it starts one background copy and treats the placement as
   unavailable until the row exists; the catalog entry names the store and a process-environment
   credential prefix distinct from the platform store's.) After the existing artifact verification succeeds, the
   preparation job copies the exact verified object versions once per allowed placement and
   records a row in `app_placement_artifacts`:
   `(revision_id, placement, artifact_sha256, image_digest, object_ref, copied_at)`, unique on
   `(revision_id, placement)`. The source is read with the platform's store credentials; the
   target is written with only that placement adapter's credentials, taken from the process
   environment and never persisted or logged.

3. **Immutability and idempotency.** A revision is immutable; a repeated prepare for the same
   revision and placement verifies the existing copy (digest equality) and returns it. A
   different digest means a new revision, never an overwrite. A revision with no copy for a
   placement is not eligible there: the allocator refuses it before intent, exactly like an
   unprepared artifact.

4. **Workers receive a placement-scoped grant.** The API selects the copy row for the worker's
   placement and signs a URL with that placement's store (Nebius S3-compatible object storage,
   or the placement registry for images). A Nebius worker therefore never sees an AWS endpoint,
   key or pre-signed AWS URL. The grant also carries the expected `artifact_sha256` and
   `image_digest`; the worker verifies what it downloaded and the agent reports the digest it
   runs, which the control plane compares with the revision before readiness.

5. **Adapters, not branches.** `PlacementStore` is an interface
   (`Copy(ctx, target) (ref, error)`); the S3-compatible implementation (`BundlePlacementStore`,
   used for Nebius object storage) holds a target `ObjectStore` bound to the placement's endpoint
   and credentials, and that same target store signs worker grants (`DownloadGrants`), so no
   separate signing method is needed. (Amended 2026-11-20 while building: the original sketch
   had `SignDownload(ctx, ref, ttl) (url, error)`, which cannot express a multi-file,
   multi-part, version-pinned bundle grant.) Tests use a fake that fails if it sees an AWS
   endpoint or credential, so the "never uses AWS credentials" acceptance is a test property, not
   a review claim.

## Consequences

- Multi-cloud placement becomes real: a revision can run on AWS and Nebius without either worker
  touching the other's storage.
- Preparation becomes provider-aware and can fail per placement; a placement whose copy failed is
  simply ineligible, and the reason is visible, rather than surfacing later as a worker download
  failure.
- Storage is duplicated per placement (bounded by the allowed providers), which is the price of
  isolation; retention follows the revision's existing lifecycle.
- The live half still needs one Nebius run with real registry/object-storage credentials; the
  contract, fake and digest checks are local.
