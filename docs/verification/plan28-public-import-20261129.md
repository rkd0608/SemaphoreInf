# Plan 28 public import preparation core — 2026-11-29 ET

Later contract update (2026-12-10 ET): the bundle cap is now 32 GiB. The evidence
below used the historical 8 GiB cap; it does not prove full-size delivery. See
[the updated bounds and verification](artifact-limit-20261210.md).

ADR-122 defines the proposed remote-import job API and trust boundary. The new
`pkg/appartifact/public_import.go` implements a local-store preparation primitive.
It is not wired to a customer API or hosted object store.

Local evidence:

- `go test ./pkg/appartifact -run 'TestPublicImport|TestLocalStore' -race -count=1`
  passed on the final diff (1.437 s package result).
- `GOCACHE=/tmp/sema-plan28-import-go-cache go vet ./pkg/appartifact` passed.
  The initial default-cache vet attempt was denied access to a Go build-cache file;
  no permission settings were changed.
- `git diff --check` passed.

The deterministic transport fixtures verify pinned hash/size identity, partial-bundle
refusal, reuse of completed verified files after interruption, changed-file transfer,
local bundle/upload identity, zero-network reuse of an existing verified bundle,
foreign-organization cache separation, corrupt/short/oversized response refusal,
encoded/error response refusal, cancellation, URL credential/query refusal and
redirect refusal without contacting the unapproved destination. Address tests include
metadata, loopback, private, carrier-grade NAT, mapped IPv4 and special-use IPv6.
The production dialer rejects an allowlisted numeric loopback destination.
No public source, GPU or cloud service was contacted. Transport fixtures do not prove
real public DNS/TLS/CDN interoperability or the deployment egress policy.

Completed files survive retry in the existing organization blob cache; partial files
are discarded. HTTP range resumption is not implemented. The local upload path can
reuse the same completed manifest. Shared object-store blob reuse still needs its
adapter; the local-core tests do not qualify it.

Remaining slice-2 work: authenticated asynchronous jobs with app-incarnation fencing,
quota/cancellation/retention, pinned source-revision resolution, existing object-store
receipt publication and selected-placement integration. Hosted public import and
private/local upload equivalence remain unproved. No paid authorization is renewed.

Ownership recovery was confirmed for chat 6b0cefbe-3e28-83e8-9555-4b8d1fac00ef.
The requested documentation commit/push remains blocked by the environment refusing
creation of `.git/index.lock` (`Operation not permitted`). Both branches remain at
fde52ec locally; no new commit or push was performed. The root binary and hook backup
remain untouched.

## Object-store publication and placement integration — 2026-11-29 ET

`ObjectStore.PreparePublic` now writes into the existing canonical manifest and
versioned blob/receipt namespace. It verifies each source file before uploading
16 MiB checksum-protected parts, records immutable part versions, and publishes
completion only after every file succeeds. Completed organization blobs survive
an interrupted import and are reused by changed-file imports. Existing upload
status/completion and placement copies consume the imported receipt directly.
Scratch holds at most one declared file at a time (manifest limit: 8 GiB); the
future job runner must reserve scratch and bound concurrency before calling it.
Storage errors other than a missing blob fail rather than triggering a remote fetch.

Final validation on this diff:

- `go test ./pkg/appartifact -run 'TestPublicImport|TestLocalStore' -race -count=1`
  passed (1.758 s package result).
- `GOCACHE=/tmp/sema-plan28-import-go-cache go vet ./pkg/appartifact` passed.
- `git diff --check` passed.

The actual storage SDK runs against the existing versioned-store fixture through
an in-memory HTTP transport, with fixture-only signing values. No TCP listener,
cloud service or public source is used. The initial fixture panicked on a nil
zero-byte request body; the transport now normalizes it to `http.NoBody`.
Tests cover interrupted import/retry, empty files, multipart content over 16 MiB,
corruption refusal, cancellation without object writes, changed-file reuse,
foreign-organization cache separation, existing upload status/completion, byte-exact
placement copying and idempotent placement reuse. These are local fixture results,
not real S3/MinIO, public CDN/TLS or hosted qualification.

The existing preparation job requires an already-deployed revision. Public import
precedes deployment, so customer imports need the separate durable job boundary
proposed in ADR-122. No customer route or background worker is enabled yet.
Authorization, app-incarnation fencing, quota/concurrency/scratch reservation,
cancellation/status and process-restart recovery remain necessary before exposure.
Private/local uploads can consume the exact imported manifest. Promoting files from
ordinary uploads into shared blobs across different manifests remains open.

## Durable job API/runner — operator run, 2026-11-29 ET

Implemented migration 0079 (included in normal startup), authenticated job creation,
status and cancellation, bounded outstanding work, idempotent requests, leased claims,
renewal and terminal source erasure. The CPU runner is opt-in through
`SEMA_PUBLIC_ARTIFACT_HOSTS` and runs one import at a time per API process. It validates
returned artifact identity, checks local scratch availability and cancels on lease-renewal
failure. HTTP shutdown cancels and joins this runner. A process restart can reclaim an
expired lease; immutable object publication is retryable, while stale leases cannot finish.
Operator provisioning must reserve scratch per API runner; this is not a global disk scheduler.

Operator result `/tmp/sema-public-import-verification.k87x54` reached real PostgreSQL 17.
The API/runner regression, durable lease/cancellation, authorization/quota, concurrent
admission/claim, artifact core race tests and normal migration-list check passed. The name-reuse
test failed at redeployment with `appdir: organization resource conflict`: its fixture omitted
the mandatory ADR-121 repository-retirement step. PostgreSQL shut down cleanly and the wrapper
settled its job. Source hashes matched that submitted run. This run is partial, not a passing gate.

The fixture now calls the existing fenced repository-retirement method. Review also added a
`retired:<app_id>` scope snapshot so an app whose deletion and repository retirement are complete
can import new weights before redeployment. Creating the next incarnation invalidates that snapshot.
Tests now require import refusal before repository retirement and successful pre-redeploy import
after retirement, followed by refusal of completion from the earlier active incarnation.
These changes require the next operator PostgreSQL rerun; no final pass is claimed.

Earlier wrapper failures were caused by unreadable owner permissions on newly created state,
logs and cache directories, consistent with an inherited umask of 0700. The wrapper now sets
umask 077 and a private TMPDIR, uses no here-documents, prints failure tails and preserves the
results path before settlement. Harness atomic writes explicitly fchmod state to 0600. All 47
harness tests passed, including the restrictive-umask regression. A wrapper failure/cleanup
smoke passed with umask 0700 and an unusable inherited TMPDIR. This fixes private-file creation;
it does not alter this chat's execution sandbox or ownership authorization.

Open: final real PostgreSQL rerun for the current diff, public CDN/TLS compatibility, terminal-job
metadata retention policy, cross-manifest promotion from ordinary uploads, and hosted end-to-end
qualification. No cloud or GPU proof or performance improvement is claimed.

## Final selected local gate — 2026-11-29 ET

Operator run `/tmp/sema-public-import-verification.K4zxnO` passed the selected Go
race regressions in `pkg/appartifact`, `pkg/appapi`, `pkg/directory/appdir` and
`cmd/sema-app`, including the corrected name-reuse fixture and pre-redeploy imports.
The API/runner test exercises real organization authorization and a real PostgreSQL
queue with an injected publisher. The artifact tests exercise the real object-store
SDK against an in-memory versioned store. These are distinct local checks, not one
hosted public-source end-to-end proof.

The wrapper retained exit code 1 because its post-test source-inventory check had
incorrect shell quoting, after all four package gates passed. Reproducing that step
confirmed a Python SyntaxError. The quoting is fixed; rerunning the repaired step
against this run's original source inventory passed, including added-file detection.
`postcheck-recovered.log` records that result. The original exit code is retained
rather than rewritten. All tested Go/SQL source hashes match the submitted run.
PostgreSQL's log confirms shutdown, its PID file is absent and the harness resource
registration is settled. No further database rerun was needed for the shell-only fix.

Raw evidence identities (scratch paths are temporary):
- `tests.jsonl`: SHA-256 `ff38a41c47a9898ad4476c89c90573eda0e811b570b45cb3be842b89c130c385`.
- `source-before.json`: SHA-256 `c5fb83c3027c0427fb93085d213f494745088976e56a505557b881b465821ded`.
- `postgres.log`: SHA-256 `b365af33c875ce2ea888b45426311d5a9d3a691c7b84954ca227ff717f9df1dc`.
- `postcheck-recovered.log`: SHA-256 `672e4c8dcbf19af90112ddbed3058b7dac8dcd0b0cdab9d83bb660e1888617bc`.

Local gate limitation: this was the selected regression suite, not the full repository
Go gate. Hosted S3/MinIO/CDN interoperability, source-revision resolver/client UX,
ordinary-upload promotion across manifests, terminal metadata/blob retention and the
paid campaign remain open. Source URLs are erased on terminal job state; terminal
metadata itself currently has no automatic pruning policy. The CPU runner is opt-in;
this result does not enable it in a deployment.
