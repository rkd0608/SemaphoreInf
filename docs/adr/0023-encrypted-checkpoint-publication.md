# ADR-023 - Encrypted shared checkpoint publication

Status: Implemented as a library and locally verified with FakeEngine, 2026-11-04.
Automatic managed recovery and production cloud qualification remain open.

Worker-local snapshot files cannot survive losing the host. Add shared encrypted storage before
implementing managed checkpoint recovery. Preserve Postgres as the sole ownership authority.

## Decision

- `pkg/checkpoint` accepts an opaque, already captured adapter snapshot with trusted tenant/session,
  model/engine/profile/schema pins, ownership generation, checkpoint generation and source cursor.
  It does not capture an engine, grant a lease, interpret state or start a process.
- Generate a new AES-256 data key for each checkpoint through a wrapping-service interface. The AWS
  KMS implementation uses GenerateDataKey/Decrypt with a configured canonical key ARN and an
  authenticated encryption context containing opaque tenant/scope digests and checkpoint ID.
  Tenant policy/grant enforcement must also be provisioned; a context alone is not authorization.
- Encrypt state and manifest separately with AES-256-GCM random nonces. Associated data binds the
  version, checkpoint ID, full scope and object kind. The encrypted manifest contains the plaintext
  size/digest; the authority index contains only identifiers, revision/cursor metadata, ciphertext
  sizes/digests and a wrapped data key. Opaque random object names reveal no plaintext content hash.
- Write immutable S3 state first, encrypted manifest second, then publish the authority index last.
  Conditional object creation prevents overwrite. It does **not** establish lease ownership.
  The Postgres publication transaction locks the session row used by ownership changes, verifies
  the exact live tenant/agent/runner/epoch using database wall time, validates the model revision
  and advances monotone state/source cursors. No object/KMS I/O occurs inside this transaction.
- Restore only committed records for the current owner, compare all expected pins, check ciphertext
  and authenticated manifest/state integrity and recheck ownership after download/decrypt. Missing
  or corrupt objects may fall back to the immediately previous committed checkpoint. Pin/schema
  mismatch, authority failure, KMS failure and transport failure stop explicitly. Never cold restart
  or declare successful recovery when verification fails.
- Restored bytes are not permission to execute. The adapter must verify its own envelope/schema,
  and the future apply/recovery controller must serialize apply with ownership changes and recheck
  the live lease. Stored source cursors alone do not reconstruct uncheckpointed inputs or outputs.

## Bounds and qualification

Each operation has an explicit positive deadline (maximum five minutes) and plaintext size cap
(maximum 1 GiB); manifest reads are capped at 32 KiB. Reads reject oversized streams. The official S3
and KMS adapters use one SDK attempt per operation. Host concurrency/bandwidth budgets, snapshot
scheduling and retention/orphan cleanup are not yet implemented. Callers must bound concurrency.
Sensitive data-key byte slices are cleared after use; this is not a guarantee of erasing every managed
runtime/crypto-library allocation. No local plaintext-key provider ships as a production implementation.

Tests use real Postgres, official Go SDKs against a local Moto S3/KMS emulator, and two sequential
Python FakeEngine processes. They establish local encryption, immutable publication, cursor/owner
fencing and verified cross-process state round trips. They do not establish AWS IAM/KMS availability,
tenant isolation policy, provider S3 compatibility, managed crash recovery, durable stream replay,
real-engine pause/export/import, or any GPU qualification gate.

Uncertain final commit outcomes require an authoritative reread before retry. Abandoned immutable
objects are invisible but consume space until a future retention process removes them. Production
schema migration/rollback, key rotation/retirement and credential/PKI operations remain deployment work.

Evidence and reproduction: [encrypted checkpoint verification](../verification/encrypted-checkpoints.md).
