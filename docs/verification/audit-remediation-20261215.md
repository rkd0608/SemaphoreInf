# Worker ingress renewal and audit remediation — December 15, 2026 ET

Local implementation and verification on the existing dirty checkout at base HEAD
`d832bf16489f2f083ff7d3b8908884b8ef4241fc`. This extends the
[HTTP lifecycle remediation](http-stream-lifecycle-20261215.md). Existing host/on-premises
work and the root `sema-app` binary were preserved. No hosted deployment, provider operation,
GPU allocation, real payment or publication was performed.

## Worker certificate renewal

Prepared workers now refresh their ingress certificate through `POST /v1/agent/renew`,
authenticated by their current `ae_` epoch credential. An optional signed CSR requests a
replacement certificate with the same allocation/epoch URI. Ordinary lease-only renewal
remains compatible. The certificate request is validated before lease renewal; issuance
locks and rechecks the running allocation, its release state, shared-host parent where
applicable, and live member epoch. Renewal does not rejoin, rotate the epoch token, clear
artifact verification, alter replica generations or change session ownership.

The worker begins renewal an hour before expiry, or a third of the remaining lifetime when
the CA clips a shorter certificate. Join and certificate refresh serialize their key requests
and installs. Failed requests or malformed responses retain the installed certificate and
retry on later lease ticks. New TLS handshakes and outbound-link reconnections use the new
certificate; a working link is not restarted merely because its epoch's certificate refreshed.
API and worker binaries both need the new implementation. CA and gateway certificate rotation
remain operator-owned; this does not extend the CA's lifetime or supply autonomous authority.

Verification includes real PostgreSQL and the production HTTP join/renew handlers, renewal
after the bootstrap enrollment credential expires, fresh gateway-to-worker TLS and a real
worker-to-gateway TLS/yamux reconnect at the same epoch. A replacement certificate is observed
on the reconnect and application bytes traverse that link. The directory tests preserve the
authority/verification/replica fields and refuse superseded, expired, terminating and
release-requested workers. API tests refuse wrong credentials, allocation, epoch and CSR;
the client retries after a malformed certificate without discarding its working credential.
The renewal threshold is exercised with a forced due time, not a twelve-hour soak.

Go vet also flagged the existing worker-link epoch-loop cancellation pattern. The exit path
now calls its current cancellation function directly; link race tests and vet pass.

## Further audit findings

| Finding | Result and evidence boundary |
| --- | --- |
| SSE recheck after a slow read | Fixed: overdue authorization/lifetime checks run before reads, after reads and between frames. A regression revokes access while a read is blocked past the recheck interval and proves that its private page is not emitted. Replay seconds are checked before duration multiplication. |
| Credit hold versus response lifetime | Fixed: the hold returns its database expiry; speech delivery stops one minute before it, reserving settlement time. Socket writes have a ten-second ceiling clipped to the request deadline, and cancellation interrupts a blocked write. A real PostgreSQL test shortens a hold, receives a partial response, then verifies zero held credit, unchanged balance, zero spend and a `not_charged` entry. A real slow-socket regression confirms undelivered output is not chargeable. This is local ledger proof, not a real payment proof. |
| Retained CLI issuer after key revoke | No defect reproduced at the server issuance boundary: retaining the exact short-lived issuer token after revocation immediately fails further grant issuance with `ErrUnauthorized`, without a cache-TTL wait. Added a real PostgreSQL regression; no authorization rule was changed. This does not claim previously issued independent service keys are children of the human login session. |
| Retained storage accounting | Existing policy confirmed: a deleted app's repository continues counting until `repository_deleted_at` records removal. Added a real PostgreSQL regression with a simulated provider removal receipt. No live registry deletion or new retention/billing policy was introduced. |

## Verification and limits

Exact selected-source, log and binary SHA-256 identities and per-package results are in
[audit-remediation-20261215.json](audit-remediation-20261215.json). Bounded local runners
registered before starting, stopped their private PostgreSQL servers, confirmed postmaster
removal, removed only their private database data and settled their harness jobs.
The Go environment omitted user credentials and disabled module downloads.

- Focused PostgreSQL/worker/credit/revocation/storage race checks passed.
- Full API, ingress, worker-link and model API race suites passed.
- Selected prepared-worker, worker-link, model/connect command checks passed, including the
  real PostgreSQL CLI-to-gateway connect path and Docker namespace-remap refusal.
- A fresh macOS CLI build/version smoke and static Linux amd64 build passed.
- Vet for API, directory, ingress, worker-link and model API packages and diff whitespace passed.
- Optional MinIO, Docker workload/compiled-worker and helper-process rows were skipped where
  their explicit fixture environment was absent. The manifest lists each skip. They are not
  covered by the passing unit, loopback, simulated-provider or PostgreSQL checks.

The later [release/customer gate packet](audit-release-gates-20261215.md) retains the actual
hosted M0 failures and hardware/application/payment/independent-user acceptance boundaries.
