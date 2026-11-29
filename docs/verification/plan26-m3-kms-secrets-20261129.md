# Plan 26 M3 / CORE-02e: KMS envelope encryption for secret versions, local, 2026-11-29

Local only, with an in-memory KMS that enforces key identity and encryption context. No AWS
call, no key created, no new authorization. Design: [ADR-119](../adr/0119-kms-envelope-secret-versions.md)
(proposed).

## What was built

- **`pkg/appsecret/sealer.go`:** a `VersionSealer` interface with `StaticSealer` (the existing
  format, unchanged) and `KMSSealer`: one `GenerateDataKey` per version, the four-key encryption
  context (`sema:organization`, `sema:app`, `sema:secret`, `sema:version`), the `SMK1` envelope,
  single attempts, data keys cleared after use, a returned key ID that must equal the configured
  ARN, and a legacy static key that opens versions sealed before KMS. `KeyRegion` accepts only a
  canonical key ARN (no alias).
- **API and delivery:** `appapi.Server` seals new versions and opens them for prepared-worker
  delivery through its sealer; `UseOrgSecretSealer` switches it to KMS after organizations are
  enabled. `PreparedWorkerDirectory.ReplicaRuntimeSecrets` takes the sealer. The local-only
  organization path keeps its static key.
- **Operator setting:** `SEMA_APP_ORG_SECRET_KMS_KEY_ARN` plus `SEMA_SECRET_KMS_CREDENTIALS`
  turn it on in `sema-app api --hosted-organizations`; `SEMA_APP_ORG_SECRET_KEY` stays as the
  legacy reader.
- **Staging:** `infra/terraform/staging/secrets_kms.tf` creates the key (rotation on, 7-day
  deletion window) with a policy that lets only the API role call `GenerateDataKey` and
  `Decrypt`, and only with exactly the four context keys. `staging_boot.py` passes its ARN in the
  API's runtime settings; `service-bootstrap.sh` accepts it for the API only, as a canonical ARN
  in the run's region, and sets the two variables.

## Evidence

| Check | Result |
| --- | --- |
| `pkg/appsecret` (7 tests, `-race`): round trip and envelope, a data key per version, refusal under any other organization/app/name/version, tampering, another key ARN, a data key from another key, legacy static versions, KMS errors, canonical-ARN parsing | pass |
| `TestPgOrganizationSecretVersionsAreSealedThroughKMS` (PostgreSQL 17): a version created through the real API before KMS stays static; one created after is stored as an `SMK1` envelope without its plaintext; its data key is bound to exactly that version's identity; the static key alone cannot open it; both open through the KMS sealer | pass |
| `TestOrgSecretKMSSealerConfiguration`: no ARN keeps the static key; an alias is refused; missing credentials fail at start | pass |
| `go test -race ./pkg/appapi ./pkg/appsecret ./pkg/directory/appdir ./cmd/sema-app` (PostgreSQL) | pass |
| `test_the_api_seals_secret_versions_through_the_runs_kms_key` and `pytest infra/validation/tests` | 597 pass, 7 skipped |
| `terraform fmt -check` and `terraform validate` (staging, no backend) | pass |

## Not covered

- **No real KMS call.** The hosted proof needs an approved staging window: create the key,
  create a version through the API, start a prepared worker that reads it, check CloudTrail
  shows the context, and check a `Decrypt` with another context is denied. The key costs about
  $1 per month while it exists (prorated); this has not been checked against a bill.
- Versions created before KMS still depend on the static key until they are re-created.
- Per-organization keys, KMS custody of the ingress CA key, and explicit environment delivery
  remain open in CORE-02e.
- CORE-02d (private worker networking on Nebius) is the other half of M3 and is not started.
