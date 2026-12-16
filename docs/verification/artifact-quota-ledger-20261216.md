# Artifact storage quota ledger preparation

2026-12-16 ET. Local continuation after ownership was transferred to
`01a27e1d-7838-7362-8f8d-29316075069f`. This is the ledger prerequisite of the
unfinished quota work, not active storage enforcement or a deployment.

The `wip_storage_quota` build now compiles in `pkg/appartifact` and
`pkg/directory/appdir`. The missing object-store quota fields, shared interface
and canonical SHA-256 checksum decoder are present. The tagged database ledger
now validates organization ownership and normalized object keys, requires bounded
future write deadlines, binds selected repair attempts to the canonical chunk and
checksum, and restricts scans/deletions to one exact bundle or blob prefix.
Broad organization prefixes, partial digests, path traversal and cross-tenant keys
are refused before a deletion callback can run.

Real isolated PostgreSQL 17 tests with Go's race detector verify competing
reservations across store scopes, retries and size conflicts, lowering limits
below retained usage, accounting for old repair attempts, no refund at grant
expiry, failed-deletion retention, successful deletion and mapping cleanup,
serialization of deletion against a new grant, and the rerunnable legacy inventory
fence. Additional unit checks cover checksum encoding and reservation boundaries.
Tagged vet passes for both packages; both packages also compile without the tag.
Exact commands, source/log hashes and test output are in the
[receipt](artifact-quota-ledger-20261216.json).

The first database setup attempts failed before server startup: the default
`initdb` was from client-only libpq; the full server then hit the sandbox's
shared-memory restriction. The successful local run used the full PostgreSQL 17
binaries outside that sandbox, with a private temporary Unix socket and TCP
listening disabled. All owned test processes exited, the database was stopped,
and the harness registrations were settled. No cloud operations were performed.

## Remaining activation gate

The two implementation files and their tests retain `wip_storage_quota`; migration
`infra/migrations/wip/0098_artifact_storage_quota.sql` remains outside production
migration discovery. The shared interface and object-store fields alone enforce
nothing. No production caller invokes `UseQuota`, and no live schema changed.
The migration number must be rechecked at activation.

Before dropping the tag, integrate reservations with every physical write and
upload grant, including manifests, completion/blob receipts, direct uploads,
public imports, promotion, concurrent placement copies and deletion. Conditional
write-once behavior and ambiguous/replayed writes must be covered; charging once
per key cannot account correctly for unlimited versions of that key. Preserve
receipt/version validation, bounded copy concurrency and tenant isolation.

Connect checksum-specific attempt mappings to status, verification and copying,
and verify normal client retry behavior. Existing organizations stay write-fenced
until their retained versions have been authoritatively inventoried; setting a
limit must not clear that fence. There is no inventory reconciliation operation
in this slice.

The ledger row lock only serializes participating quota calls. Grant expiration
alone does not prove an already-started object request has finished. Deletion must
fence or reconcile in-flight uploads before reclaiming reservations; the current
callback contract by itself is insufficient proof. Verify this against an actual
S3-compatible implementation before claiming physical-byte enforcement. Optional
MinIO/real-object-store and hosted qualification remain unexecuted.
