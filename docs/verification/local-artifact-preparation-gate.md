# Revision-bound CPU artifact preparation

The hosted API with object storage enabled accepts operator enrollment at
`POST /v1/artifact-preparation/jobs`. The request names the organization, app, and
active or desired revision. Enrollment returns the job ID and a twenty-minute credential.
The directory stores its hash and binds it to the revision, canonical spec digest, and artifact
manifest digest. A job credential authorizes only that job. A live unfinished enrollment
cannot be replaced. A later enrollment can replace an expired unfinished job.

Trusted CPU orchestration supplies the returned token in the process environment and runs:

```sh
sema-app prepare-artifacts --job "$job_id" --artifact-root "$worker_store"
```

The command uses `SEMA_API_URL` and `SEMA_ARTIFACT_JOB_TOKEN`. It checks the returned spec
and artifact identities, streams version-specific MinIO reads, and independently verifies
the files before atomic publication. Read grants expire within ten minutes and by the job
deadline. The command reports the checked spec and manifest digests only after successful
preparation. The API accepts an exact result after recording grant issuance. The exact result
can be resubmitted while the credential is live. Completion closes further grant issuance.
The credential is issued to trusted orchestration, whose report is the authority for successful
materialization.

`AllocatePreparedRevision` checks the current release, preparation result, and pinned secret
references within the transaction that records allocation intent. The provider request
and allocation ledger carry the exact revision and artifact digest. A provider must implement
the prepared-revision boundary. The generic scaler still serves legacy apps.

## Local verification, 2026-11-12

The integration test uses real PostgreSQL and MinIO, the hosted TLS handler, and the compiled
CPU command over the local management listener. It denies enrollment with a tenant key, input
with a tenant key or another job ID, completion before grant issuance, and a mismatched result.
The exact compiled command result unlocks one fake provider call with the revision, image, spec,
and artifact binding. A different revision with identical bytes stays blocked. The previous
MinIO upload and exact-version checks run in the same suite.
[Integration test](../../pkg/appapi/object_artifacts_test.go)

Three focused race runs, the full PostgreSQL-backed Go race suite, vet, and module verification
passed. The wrapper stopped MinIO and PostgreSQL and removed their temporary stores.

Production worker enrollment, provider delivery and verification, bucket policy and retention,
and workload-specific dependency preparation remain open. The allocation proof uses a fake
provider. No GPU allocation is part of this rehearsal.
