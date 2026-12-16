# Artifact quota enforcement integration

2026-12-16 ET. Implements the user's request to finish uploads, placement copies,
inventory reconciliation and safe deletion, with local verification. This
supersedes the activation gaps in the [ledger prerequisite](artifact-quota-ledger-20261216.md).
No runtime deployment, paid resource launch or IAM attachment was performed.

## Implemented contract

The hosted API and placement controller now attach the same PostgreSQL quota
ledger. Migration `0098_artifact_storage_quota.sql` is in the normal startup
migration list; the WIP build tags are removed. The existing default is 100 GiB
per organization, shared across configured physical store scopes. The operator
can set a limit up to the existing 1 PiB bound. Lowering a limit does not erase
usage or clear the legacy inventory fence.

Reservations commit before any remote write or upload grant. Manifests,
completion/blob receipts, signed upload attempts, public imports, upload promotion
and placement-copy parts all use that boundary. Metadata reserves its bounded
maximum (256 KiB per manifest; 16 MiB per completion/blob receipt), so reserved
bytes can exceed actual stored bytes. Failed, ambiguous and superseded attempts
remain charged until confirmed fenced deletion. Grant expiry alone refunds nothing.
This is a physical **payload reservation** allowance, not a complete S3 invoice:
request charges, zero-byte tombstone metadata, database rows and other provider
fees remain operator overhead.

Canonical bundle IDs, file hashes and receipt-version verification remain in
place. Each server-written canonical key resolves through the durable ledger to a
random physical generation; signed uploads use checksum-bound random attempt
keys. Retrying the current checksum reuses its reservation, while repair bytes get
a separate attempt. Status and completion snapshot the selected keys. Downloads
and copies resolve the same physical keys and pin immutable versions. Existing
completed layouts remain readable after reconciliation. Copy buffers and the
existing eight-part concurrency bound are unchanged; remote I/O holds no database
transaction.

All payload writes require signed/conditional `If-None-Match: *`. Server-side
ambiguous responses are resolved by reading back the exact size and SHA-256, not
by trusting an ETag. The CLI accepts a conditional replay refusal only when its
grant carries that condition; full completion still verifies the file hashes.
The API returns safe typed quota/inventory failures (429/503).

Before its first quota write, each store verifies enabled versioning, SHA-256
checksum refusal without retaining the bad payload, enforcement of both
conditional headers and retention of a zero-byte deletion fence. An endpoint
that ignores a checksum or either condition is refused. The probe uses a fresh
operator-owned `quota-probes/` prefix and deletes its exact versions afterward;
failed capability checks refuse tenant writes. This is a compatibility check,
not a hardware/provider qualification claim.

## Deletion and reconciliation

Deletion first commits a durable prefix fence and operation ID. It captures
physical keys, then performs remote I/O outside a transaction. Each captured key
receives an ordinary zero-byte current object through a conditional write; it is
**not** an S3 delete marker. All other versions of those keys are removed and a
complete bounded version scan confirms only the fences remain. Only the current
durable operation may then retire aliases and release the reservations. Retired
keys are never reused; a later copy/import gets fresh physical keys.

Timeouts, failed removals and ambiguous database commits preserve charges and the
write fence. Retrying the same cleanup resumes safely. A superseded callback
cannot refund a newer generation and never mutates physical keys it did not
capture. Retention uses this same path for redundant upload attempts while
preserving the verified shared blobs; existing placement-reference eligibility
checks still decide which bundles/blobs are allowed to be removed.

Real local MinIO demonstrated that fencing can wait behind an open upload body.
The test bounds that attempt, checks that it retains its charge/fence, completes
the upload and retries deletion successfully. Replaying the old signed URL after
the refund is refused. A delayed-request service fixture also exercises the
opposite ordering: the fence completes first and the late upload receives 412.

Reconciliation durably sets `inventory_ready=false` and advances an operation
epoch before scanning. It counts **all retained versions** in every supplied
store, refuses missing historical scopes, invalid/partial/oversized scans and
retired keys with unexpected payload, and publishes only the current epoch.
Failures keep writes fenced. It takes the greater of an existing reservation and
the observed retained bytes for each key: absence is never evidence that a delayed
write cannot finish. Only deletion reclaims those reservations. The database's
existing five-second idle transaction guard remains enabled throughout.

## Operator rollout

These steps describe a future reviewed rollout, not actions performed in this
session. Preserve the ordinary exact-source, IAM and paid-launch approval gates.

1. Stop/revoke **and drain** all pre-quota writers and outstanding pre-quota upload
   authority before activation. Expired URLs alone do not prove in-flight
   requests have stopped. Inventory must include every historical artifact store.
2. Review and apply migration 0098 through the normal migration path. Organizations
   present at migration are write-fenced; new organizations start with a fresh
   account. Do not clear a legacy fence by changing its limit.
3. Protect retired physical-key tombstones from lifecycle/external deletion.
   Disabling versioning, deleting fences or admitting untracked unconditional
   writers breaks this storage contract. Keep buckets private, retain encryption
   and the existing scoped runtime credentials. Placement stores require the same
   conditional-write capabilities; unsupported stores fail closed.
4. Review the local Terraform cleanup permission change. API/control roles need
   `s3:DeleteObjectVersion` only under `release-artifacts/*` and `quota-probes/*`,
   alongside existing read/write/list/versioning rights. Placement credentials
   require equivalent rights in their own bucket. The controller's platform-source
   store remains a read-only consumer. No live IAM permissions were changed.
5. With the existing process-only DSN and artifact-store configuration, use the
   actual operator command (the complete placement catalog is required):

   ```sh
   sema-app artifact-storage status --org ORG_ID
   sema-app artifact-storage reconcile --org ORG_ID --catalog REVIEWED_CATALOG --confirm-writers-fenced
   sema-app artifact-storage limit --org ORG_ID --bytes BYTES
   ```

   `--bytes 0` restores the default. `--confirm-writers-fenced` asserts the reviewed
   writer/drain, complete-store and tombstone-retention prerequisites; the CLI
   does not claim to establish them automatically. There is no customer endpoint
   for setting limits or marking inventory ready. A scan is bounded to 100,000
   returned versions per store and 100,000 accumulated object keys; overflow
   refuses and leaves writes fenced. Maintenance has a ten-minute operator deadline.
6. Resume reviewed services only after inventory is ready and the exact live
   storage capabilities, policy access and ordinary hosted acceptance are checked.
   Preserve scoped storage access logging/data-event monitoring and encryption;
   local policy validity and mocked Terraform tests do not prove live access.

## Verification and limits

The [receipt](artifact-quota-enforcement-20261216.json) records final source hashes,
commands, raw logs, the compiled binary, optional skips and cleanup. The main
race suite ran against real local PostgreSQL 17 and MinIO on a private temporary
filesystem. It verified repairs, grant replay, refusal before over-quota copy/import
writes, concurrent copies/reuse, immutable download grants and deletion/recreation.
Additional tests verify multi-page retained-version inventory, unknown scopes,
failed/stale inventory epochs, stale deletion finalizers, API/CLI failures,
retention accounting, blob deletion/reimport and maintenance beyond five seconds
without changing the database guard. The existing hosted artifact API also passes against real PostgreSQL/MinIO with
the compiled CLI and enrolled CPU preparation worker, including authenticated
repair/resume, exact downloads and worker delivery. Its fixture resolves physical
attempt keys and retains reservations when removing an exact test version. The
optional Docker bootstrap was not enabled. Vet and the CLI build pass.

Terraform's mocked-provider suites pass for staging and the hosted CPU module.
The IAM skill's `iam-policy-autopilot` analysis was run against the SDK source with
`--service-hints s3 --tf-dir infra/terraform/staging`. Its broad optional ACL,
retention, object-lambda and KMS branches were not added to the roles. The sole
added action is its `s3:DeleteObjectVersion`, restricted to the two prefixes.
IAM Access Analyzer `ValidatePolicy` returned no findings for both the analyzer
output and the narrowed cleanup delta. The latter used a representative bucket
ARN to validate the statement shape; this is not an access simulation or proof
that a deployed principal can use the real bucket.

PostgreSQL, MinIO and all test children stopped; private filesystems were detached
and their owned test images removed after recording hashes. Logs and binary
identities remain. Hosted AWS/Nebius interoperability, live policy access,
production inventory/drain, GPU/application/payment acceptance and other release
gates remain unexecuted. Optional skips in the receipt are not credited as passes.

Sources checked on 2026-12-16: [S3 conditional-write behavior](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes.html)
and [enforcement of conditional writes](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes-enforce.html).
Local contract tests, rather than presumed S3 compatibility, determine the adapter's
accepted behavior. The final checksum probe accepts the observed
`XAmzContentChecksumMismatch` refusal as well as `BadDigest`, and verifies that no
object was retained; the extension is also defined in [MinIO's error table](https://github.com/minio/minio/blob/master/cmd/api-errors.go).
