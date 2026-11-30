# Plan 28 retention and rehearsal preparation — 2026-11-29 ET

This closes the first retention implementation card in slice 2. It does not qualify
complete storage reclamation or change the GPU lifecycle/release policy.

## Policy and implementation

- Terminal import-job metadata becomes eligible for pruning after seven days without
  a successful resubmission. Source URLs already disappear at terminal state. Successful
  idempotent resubmission locks and refreshes the existing job, so pruning cannot race
  that transaction. Expired queued work and expired work with no live lease become
  terminal and erase their request/lease. A currently live lease is preserved.
- Cleanup can remove redundant upload chunks only for a blob-layout bundle whose
  completion receipt records publication at least 24 hours earlier. It revalidates the
  canonical immutable blob versions before deleting chunk versions. Bundle manifests,
  completion receipts and shared blobs remain. Missing/uncertain blobs refuse cleanup.
- Legacy chunk-layout consumers, receipts with unknown publication time and unfinished
  resumable uploads remain. Shared/orphan blobs are retained until an authoritative
  reference/expiry policy exists. These retained bytes must stay in cost inventory.
  This policy deliberately does not infer safety from age alone.

New completion receipts record publication time. Legacy receipts remain readable but
are not silently assigned an age or converted to the new layout.

With public imports enabled, a separate retention goroutine processes at most 100
expired rows and 100 terminal-history rows per step and one 64-key page of the configured source bucket
per hour, with a two-minute context bound. It follows the returned continuation cursor;
restart begins a new scan. A full batch emits a backlog warning. Eligibility at seven
days/24 hours is not a guarantee of deletion at that exact age: batch size, scan progress,
failures and downtime can delay it. Each page reports its own inspected/deleted counts;
one page is not a whole-bucket or account inventory. Import preparation has its own
execution slot and is not blocked behind these storage checks. API shutdown cancels
and joins both goroutines.

No infrastructure teardown, shared-blob deletion or model-specific behavior is added.
The retention worker runs only with the operator-enabled public-import feature. No
running service was enabled by this source edit.

## Local evidence

- `go test ./pkg/appartifact -run 'TestArtifactRetention|TestUploadBlobReuse|TestPublicImport|TestLocalStore' -race -count=1`
  passed on the final relevant artifact diff (1.921 s package result).
- API, directory and command packages compiled with `go test ... -run '^$'`.
- `go vet ./pkg/appartifact ./pkg/appapi ./pkg/directory/appdir ./cmd/sema-app` passed.
- Shell syntax and repository whitespace checks passed.

The artifact tests use the real object-store SDK with an in-memory versioned endpoint.
They traverse multiple bounded pages, remove only redundant old chunk versions, preserve
other manifests and shared blobs, preserve recent/unfinished/legacy/unknown-age content,
and refuse cleanup when a blob part is missing. This is not real S3/MinIO evidence.

The new PostgreSQL test covers expired work, a preserved live lease, source erasure,
terminal metadata pruning, batch limits and refreshed successful requests. It is written
and compiled but has not run in this execution sandbox. The operator wrapper includes
it, the prior job/API regressions, the new CLI/reuse tests and existing local project
upload/deploy tests. A passing operator rehearsal is still required before this card's
SQL gate is complete. The earlier passing operator run is evidence only for its earlier
source revision.

All checks here were CPU-only. No model payload download, cloud/GPU run or provider
resource deletion occurred. Source changes remain uncommitted because Git writes are
restricted in the agent environment.

## Remaining boundaries

A full selected-path rehearsal with the real object store and public source/CDN remains
open, as do authoritative cleanup of orphan/shared blobs, historical-layout backfill,
and storage-quota/cost qualification. Scan throughput and retention backlog need to be
measured before offering a deletion-time SLO. These are distinct from Plan 28 slice 3's
next task: measured common recycle overhead with unchanged release/integrity gates.

## Operator rehearsal passed, 2026-11-29 ET

Run `/tmp/sema-public-import-verification.R4a199` exited 0. The expanded selected
PostgreSQL/race gate passed, including expiry/history pruning, job/API lifecycle,
CLI source/reuse checks and existing project upload/deploy checks. Source hashes
matched. PostgreSQL stopped, its PID file is absent and the job registration settled.
This supersedes the pending-SQL status above for that tested source revision. It is
not a real source-bucket or public-CDN retention/serving proof.
