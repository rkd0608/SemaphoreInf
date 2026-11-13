# Versioned artifact preparation with MinIO

On 2026-11-12, the CLI-06 object verifier and CPU preparation command were exercised
against a disposable loopback MinIO server. The server was built from
`RELEASE.2025-10-15T17-29-55Z` (Go module `v0.0.0-20251015172955-9e49d5e7a648`).
The build used darwin/arm64 and its SHA-256 was
`37fc8a5cd0561cbe5d0172c6c8cbf24d66ab8b4cbeb1ca6fdfee466ca2a5d354`.
[MinIO release](https://github.com/minio/minio/releases/tag/RELEASE.2025-10-15T17-29-55Z)

The storage code accepts an S3 client with an operator-configured endpoint. The object prefix
binds the organization, app, and canonical manifest digest. Completion streams every declared
file, checks its size and SHA-256, and conditionally creates one receipt with the checked version
IDs. A private versioned bucket must separate upload permissions on `files/` from verifier
permissions on `complete.json`. Referenced object versions and the receipt must be retained
for the life of the release. The verifier and grant issuer are trusted control-plane components.
[MinIO S3 compatibility](https://minio.community/community/minio-object-store/reference/s3-api-compatibility.html) ·
[Versioned reads](https://docs.aws.amazon.com/AmazonS3/latest/API/API_GetObject.html) ·
[Conditional writes](https://docs.aws.amazon.com/us_en/AmazonS3/latest/userguide/conditional-writes.html)

The CPU command accepts one array of ten-minute, version-specific read grants in canonical
file order on stdin. Pass the array directly from trusted orchestration. The command rechecks
each returned version, size, and SHA-256, then atomically publishes the bundle into the existing
worker store. Standard output contains only the manifest digest.

```sh
sema-app prepare-artifacts --org "$org" --spec "$spec" --artifact-root "$store" \
  --object-grants-stdin
```

The loopback test covered incomplete bundles, wrong same-size bytes, a zero-length file,
two concurrent completions with one receipt version, a foreign prefix lookup, a tampered
signature, and a later overwrite of a verified key. The compiled CPU command retrieved the
recorded version and the worker verifier resolved the exact payload. Failed preparation left
no mountable bundle. The test wrapper stopped MinIO and PostgreSQL and removed their temporary
stores. [Integration test](../../pkg/appartifact/objects_test.go)

Three focused race runs, the full PostgreSQL-backed Go race suite, vet, and module
verification passed.

Hosted API authorization, direct resumable upload, grant issuance to an enrolled preparation
job, provider bucket policy and retention verification, and the pre-allocation gate remain open.
The earlier [local Docker proof](local-artifact-bundles.md) covers read-only mounting. The
MinIO run stops at verified CPU materialization and worker store resolution.
