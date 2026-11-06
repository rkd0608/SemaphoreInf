# Encrypted shared checkpoint foundation

Date: 2026-11-04. Local CPU/FakeEngine verification only. No cloud resources, source transfer, GPU
allocation or deployment. [ADR-023](../adr/0023-encrypted-checkpoint-publication.md).

## What changed and why

Local NVMe snapshots survive a child restart while its disk exists. Shared encrypted checkpoints
provide a prerequisite for restoring state after replacing a worker. `pkg/checkpoint` now writes
encrypted state and an encrypted manifest to an S3-compatible store, with a final Postgres publication
transaction. This is a library boundary, not a new customer API or an automatic recovery controller.
Existing runnable dev services continue their resident-resume behavior.

The directory rejects checkpoint publication from an old owner even when it finishes object uploads
after a newer ownership epoch commits. An object-store `latest` pointer cannot provide this lease
fence by itself. The new `0003_checkpoints.sql` index is append-only in the application path, scoped
through the sessions row; Postgres remains the sole authority. Development bootstrap/test migrations
include this table. Production role/migration administration is not provided by this bootstrap.

## Implemented guarantees

- Per-checkpoint AES-256 data keys; independent AES-GCM authenticated state and manifest. KMS wrapping
  binds tenant/scope digests and checkpoint ID. Tenant names, state and transcripts are excluded from
  KMS context, which may be logged by the service. Encrypted manifest includes plaintext size/digest.
- Random object names, signed immutable S3 writes (`If-None-Match: *`), no automatic SDK retries.
  Object uploads complete before the exact live owner can publish a directory record.
- Publication validates tenant, session, agent, runner, lease generation, current database expiry,
  session status, model revision, increasing checkpoint generation and nondecreasing source cursor.
  It serializes with ownership changes and rolls back on write failure.
- Restores require current ownership and expected model/engine/profile/schema pins, verify both
  ciphertext records and authenticated contents, and recheck ownership before returning bytes.
  A missing/corrupt newest object pair can fall back to the immediately previous committed pair.
  Key/authority/network failures remain errors; no cold-start fallback is introduced.
- Explicit operation deadline and size limits; bounded object reads including chunked responses.
  These are per-operation limits, not host concurrency, bandwidth, heap or GPU measurements.

## Evidence

- A separate Python FakeEngine process exports a real adapter snapshot containing pending output,
  then exits. Go encrypts and uploads it through official S3/KMS clients to a local emulator and
  publishes it through real Postgres. After an ownership change, fresh storage clients download and
  verify it. A second Python process restores it through the adapter and reproduces the saved pending
  output and source cursor. No in-process engine object is shared between the two processes.
- Object inspection finds ciphertext rather than engine/playback fields; a second write to the same
  S3 object is rejected. Removing the newest committed state object restores the previous valid pair.
- Fault tests cover interrupted first/second object upload, missing/corrupt objects, modified ciphertext
  even with a recomputed ciphertext digest, modified manifest, swapped wrapping key, tenant/scope/pin
  mismatch, key-service unavailability, authority loss and ownership changes during upload/decryption.
- Real Postgres tests cover monotone cursors, failed publication rollback, closed/draining/expired
  owners, missing sessions/leases, tenant/agent/runner mismatch, model revision changes and old-owner
  publication racing a committed ownership change.
- Signed S3 wire tests check conditional creation, cancellation, bounded ordinary/chunked reads,
  missing objects and explicit access-denial errors. KMS contract tests check key allowlisting,
  encryption context, AES-256 key shape, single attempts and clearing rejected key bytes.
- The complete local Go race suite passes, including the separate CP/agent executable smoke.
  Python regressions pass: 35 adapter/bench tests and 36 validation tests. Coverage floors pass:
  checkpoint 93.3% (final targeted run), directory 86.0%, agent 86.0%, agentrpc 85.3%, gateway 79.0%, sessions 84.0%,
  runnerlink 88.5%, admission 100% and placement 97.6%. Go and Python lint/format pass.
  No remote CI run is claimed.

CI now installs a locked isolated storage-test environment and uses an emulator wrapper around the
race/coverage suites. It chooses a temporary loopback port and terminates the emulator in `finally`.
MinIO images were unavailable from Docker Hub and Quay during this run; no MinIO compatibility claim
is made. Moto is an emulator, not evidence of actual AWS IAM, KMS or S3 deployment behavior.
After verification, the disposable checkpoint database was removed and the local emulator and
Postgres instance were stopped. No runtime credentials or private keys were added to the repository.

## Reproduce

Use an **owned disposable database**, a prepared runner environment and Go 1.25:

```sh
uv sync --project runner --locked
uv sync --project infra/storage-tests --locked
export SEMA_TEST_PG='postgres://semaphore:semaphore@127.0.0.1:5432/sessions?sslmode=disable'
export SEMA_TEST_PYTHON="$PWD/runner/.venv/bin/python"
uv run --project infra/storage-tests --locked python infra/storage-tests/run_checks.py -- \
  go test -race ./pkg/checkpoint ./pkg/directory -run 'Checkpoint|Encrypted|S3|KMS|Corruption|Authority|Validation' -count=1 -v
```

Integration helpers truncate the disposable database's session tables. The fixture only accepts an
explicit loopback HTTP emulator and uses fixed non-secret emulator credentials. No cloud credentials
are discovered. To include the separate-service smoke, follow the binary setup in
[agent RPC verification](agent-lifecycle-rpc.md) and run the wrapper with `go test -race ./...`.

## What remains

1. Wire capture/upload/restore into supervised agent execution and authenticated CP recovery commands,
   including a real quiesce barrier, lease checks at apply, capacity-preserving managed reassignment,
   safe retries/discovery and explicit failure/state-loss reporting.
2. Restore the complete execution/playback/cursor inventory and prove interrupted-input/output recovery.
   A stored cursor alone does not provide exactly-once delivery or repair a lost media stream.
3. Add host I/O/concurrency budgets, scheduling, retention/orphan collection, rollback-compatible
   migrations, workload credentials and tenant-scoped bucket/KMS policy; qualify key rotation and
   retirement. Current KMS instances permit one configured canonical key ARN.
4. Qualify actual cloud endpoints and real-engine pause/export/import. The current MiniCPM-o binding
   is still checkpoint-disabled. No complete GPU state, GPU worker recovery, full-hour soak or measured
   admission profile has been proved by this change. Wave 2 remains open.

Primary references: [S3 conditional writes](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes.html),
[KMS encryption context](https://docs.aws.amazon.com/kms/latest/developerguide/encrypt_context.html).
Context binds data cryptographically; identity policy and grants must independently authorize access.
