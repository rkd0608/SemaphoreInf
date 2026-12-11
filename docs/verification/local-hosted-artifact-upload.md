# Hosted artifact API rehearsal with MinIO

Later contract update (2026-12-10 ET): the bundle cap is now 32 GiB. The evidence
below used the historical 8 GiB cap; it does not prove full-size delivery. See
[the updated bounds and verification](artifact-limit-20261210.md).

The hosted organization API can use a private, versioned MinIO bucket. Enable the existing
hosted organization mode and supply these settings to its process.

- `SEMA_ARTIFACT_S3_BUCKET` names the private bucket.
- `SEMA_ARTIFACT_S3_ENDPOINT` is its HTTPS origin or an explicit numeric loopback test origin.
- `SEMA_ARTIFACT_S3_REGION` is the S3 signing region.
- `SEMA_ARTIFACT_S3_ACCESS_KEY`, `SEMA_ARTIFACT_S3_SECRET_KEY`, and the optional
  `SEMA_ARTIFACT_S3_SESSION_TOKEN` are process-only credentials for the API.

The CLI uses the same `artifact upload --org --spec --source` and
`artifact status --org --app --artifact` commands. For object storage, it asks the authorized
organization API for five-minute PUT grants. Each grant binds one 16 MiB-or-smaller chunk key
and SHA-256, with signed content length for nonempty chunks. The CLI sends bytes directly to
MinIO and sends the organization bearer only to the API. Status reports committed contiguous
offsets. Rerun the same command to resume or use `--restart` with corrected bytes after a full-file
integrity failure. The existing manifest limit is 256 files and 8 GiB per bundle.
[S3 PutObject contract](https://docs.aws.amazon.com/AmazonS3/latest/API/API_PutObject.html)

The verifier streams the chunks in manifest order and checks every file's size and SHA-256.
It publishes a receipt containing the exact chunk versions. An upload grant issued before
completion can create a later version until it expires. That later version cannot change the
completed bundle because the preparation command reads the versions named in the receipt.
Initial deploy and staging with the object backend require the matching completed artifact ID.
The earlier whole-file receipt format still works for CPU preparation.
[CPU preparation proof](local-minio-artifact-preparation.md)

## Local verification, 2026-11-12

The hosted handler ran over local TLS with real PostgreSQL 17 and MinIO
`RELEASE.2025-10-15T17-29-55Z`. The compiled CLI used the numeric loopback management entry
point to resume after a committed 16 MiB chunk and sent the remaining bytes directly to MinIO.
The test covered foreign and read-only credentials, a misaligned offset, invalid signed bytes
and length, missing chunks, wrong whole-file bytes, incomplete deployment refusal, completed
reuse, and exact CPU materialization after an earlier grant overwrote the current chunk.
[Integration test](../../pkg/appapi/object_artifacts_test.go)

Three focused race runs, the full PostgreSQL-backed Go race suite, vet, and module verification
passed. The wrapper stopped MinIO and PostgreSQL and removed their temporary stores.

Production bucket IAM, retention, and cleanup policy remain open. The later
[revision-bound CPU preparation proof](local-artifact-preparation-gate.md) covers job grants
and allocator enforcement with a fake provider.
