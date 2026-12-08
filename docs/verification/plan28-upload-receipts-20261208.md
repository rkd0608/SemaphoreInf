# Plan 28 upload receipts for the private delivery companion

2026-12-08 ET. Locally implemented and verified. No paid or hosted run, cloud mutation,
image publication or GPU allocation. This closes a measurement gap in the existing
`prepared-delivery` workload; it does not complete all Plan 28 delivery/cache work.

## Observed gap

The workload already exercised a two-file interrupted upload, resumed cold deployment,
unchanged deployment and changed-file promotion. It checked committed offsets and the
preparation-reuse receipt, then joined three useful replies to their serving revisions and
the app incarnation. Those checks did not measure how much data each CLI invocation sent.
A complete server offset by itself cannot prove that the client avoided retransmission.

## Implementation

`sema-app artifact upload --report PATH` now writes a private atomic JSON receipt after local
spec/manifest validation, including on authentication/transfer/completion failure. Existing
stdout status JSON is unchanged. Report collection is optional for other callers and enabled
by the existing private delivery workload.

The receipt records a unique invocation ID, organization/app/manifest identity, initial
validated server file offsets and completion state, elapsed time, outcome and completion,
PUT-call counts and payload sizes. It separates payload acknowledged by a successful response
from payload attempted without confirmation. For signed-object upload, grant metadata requests
do not count as data PUTs. Empty-file PUTs count as operations with zero payload bytes.
The receipt omits endpoints, signed grants, credentials, source paths, file contents and error
messages. Artifact file names, sizes and hashes are retained as part of the manifest.

These are **CLI PUT payload and acknowledgement counters**, not packets, physical wire bytes,
storage bandwidth or provider billing. A failed reply can follow a committed chunk. The next
invocation reads server progress; unconfirmed bytes are not labelled rejected or uncommitted.
Abrupt termination can leave an `in_progress` receipt, which cannot qualify the cohort.

The harness keeps five distinct raw reports in the existing workload directory, records their
hashes even when the CLI raises, and validates this sequence:

| Upload invocation | Required acknowledged payload | Required starting progress |
| --- | --- | --- |
| Initial, missing second file | Shared file only, then failure | Neither file committed |
| Resume and cold deploy | Initial second file only | Shared file committed |
| Unchanged redeploy | Zero PUTs and zero payload | Bundle already complete |
| Changed manifest, missing changed file | Zero PUTs, then failure | Shared file reused |
| Changed-file upload and promotion | Changed file only | Shared file reused |

Both files are nonempty. Each measured attempt must have the right manifest, app and
organization, a distinct ID, expected offsets and outcome, valid elapsed time and no
unconfirmed PUTs in this intentionally controlled missing-file sequence. Missing receipts,
receipt drift, extra transfer or wrong identity fail the check. This does not forbid ordinary
uploads from reporting unconfirmed data; it prevents this particular cohort from claiming
exact transfer reduction with uncertain measurements.

`steps.delivery_transfer` joins the validated counters to the existing cohort/revision/usage
evidence. `steps.delivery_manifests` and `steps.delivery_identity` retain the inputs needed for
closeout. Native closeout re-reads all five raw reports, checks their hashes and semantics, and
compares the result with the saved summary. Historical runs without these measurements retain
their narrower evidence scope; their offsets do not become new transfer proof.

## Local verification

- Localstack and validation suites: **1270 passed, 7 skipped**. Optional skips remain unproved.
- Full `cmd/sema-app` Go race suite and Go vet: passed. Other environment-gated PostgreSQL,
  object-store and Docker tests were not supplied their services in the broad CLI run.
- `TestPgArtifactCLIResumesAndStagesVerifiedBundle`: separately passed with real private
  PostgreSQL and the real API/local artifact store. The CLI persisted an unconfirmed chunk
  after a simulated lost reply, retained integrity-refusal evidence, reported successful
  completion and then zero PUTs on unchanged upload. The database stopped and its PID file
  was absent afterward.
- Loopback HTTP tests independently count payload received by local-API and signed-object
  fixture handlers. They cover commit followed by a failed reply, resume using the committed
  offset without resend, unchanged no-op, acknowledged transfer and zero-byte operation counts.
  They also check that tokens, signed URL material and endpoint URLs do not enter the report.
- Python checks exercise the five-cohort adapter, wrong-revision refusal, missing/tampered
  raw receipts, wrong counts despite matching hashes, cross-organization identity, duplicate
  attempt IDs, invalid elapsed time, failure-receipt retention and native closeout rehashing.
- Touched Python Ruff, Go formatting and diff whitespace checks passed.

No new Docker/MinIO worker cohort was run in this slice. Existing cache/upload behavior is
reused; the measurement code does not change artifact authority or reuse policy. The complete
five-upload, three-reply sequence is simulated here. Its hosted proof, actual prepared-worker
serving and repeated timing still require the approved companion run with freshly built CLI
and platform artifacts.

## Next gate

Keep `prepared-delivery` and `public-prepared-delivery` in the existing bounded CPU
product/load companion window where supported. They do not replace any M0 row or duration.
Fresh-worker reuse of a retained, verified placement copy remains a separate executable gate
requiring a compatible copy placement, worker lifecycle observations and exact cache identity.
Public/local manifest equivalence and hosted image/weight placement measurements also retain
their existing evidence boundaries. Do not call this a registry mirror or persistent worker
cache proof. [Build/proof order](../plan/pre-m0-backlog.md).
