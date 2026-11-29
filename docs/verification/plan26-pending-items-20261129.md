# Plan 26 pending items, local (2026-11-29)

Scope: the free, local Plan 26 items left after M1–M3 work, done after the user's decisions of
2026-11-29. Local only: no cloud, no paid run, nothing applied to Terraform state. Nothing here is
committed yet.

## Decisions (user, 2026-11-29)

1. Deleted app names reusable once the delete completes, with an app ID first (ADR-121).
2. Developers may mint the 5-minute, single-app session key that `connect` uses.
3. Registry storage cap: 100 GiB per organization by default.
4. Console test page in the existing console design, after a mockup the user approved.

## Built

- **Developer try-app keys (J5).** `IssueOrgAppSessionKey` falls back to a human-only
  `try_app` permission (owner, admin, developer) for keys of at most 300 s; the key records
  `created_by` (migration 0075), and a developer can revoke only keys they minted. No API or
  CLI change; `connect`'s refusal text now names developers.
- **Console test page (J5 second half).** A Test tab per app (`console/src/pages/app/AppTest.tsx`)
  in the approved design: WebSocket (grant as the `sema-grant.` subprotocol), HTTP streaming
  (POST with the grant, app path field) and WebRTC (one SDP offer, one answer, the convention of
  the reference apps). Each run mints a 5-minute key with the person's session, mints one grant
  with it, and revokes the key on every path; neither is stored. The gateway origin is the
  console's own (hosted) or `VITE_SEMA_GATEWAY_URL` (local). Demo mode simulates the run. The dev
  proxy keeps a page-set `Bearer svc_` header instead of replacing it with the console token.
- **Organization archive queues repositories (J3c gap).** Archiving marks every app
  `deleted_at`, so the repository sweeper removes their platform repositories.
- **Registry storage cap (ADR-118 §6).** The push-credential API sums the organization's image
  sizes (ECR `DescribeImages`, per known app repository) and refuses with HTTP 409 at the cap;
  default 100 GiB, operator override `PUT /v1/operator/orgs/{org}/registry-limit` (migration
  0076); unreadable usage refuses with 503. Staging Terraform adds `ecr:DescribeImages` to the
  API's registry policy (validated locally, not applied).
- **Worker link wiring (ADR-120).** `sema-app durable-gateway --worker-path=link
  --worker-link-listen ADDR` serves worker links (live check: `PreparedWorkerEpochLive`) and
  routes the worker hop over them; `sema-app prepared-worker --worker-path=link
  --worker-link-gateways host:port,...` (or `SEMA_WORKER_LINK_GATEWAYS`) opens links and listens
  on nothing. `dial` stays the default.
- **Plan 25 D2.** Admission transactions set `lock_timeout` 500 ms and `statement_timeout` 2 s
  in their first pipelined batch (no extra round trip); a time limit becomes the typed
  `overloaded` refusal; the waiting pick restores the admission's lock limit instead of none.
  Flags `--admission-lock-timeout`, `--admission-statement-timeout`.
- **Plan 25 D3 circuit breaker and flags.** 5 consecutive database-level failures (time limits,
  connection errors, shutdown, too many connections) open it for 2 s; new arrivals get
  `overloaded`, sessions already waiting hold; one half-open probe. Flags
  `--admission-concurrency`, `--admission-queue`.

## ADR-121 app incarnation ID

Built after the user chose "app ID first" and option B of
[ADR-121](../adr/0121-app-incarnation-id.md):

- Migration 0077: `app_incarnations` and `app_registry.app_id`, backfilled for existing apps;
  the API returns `app_id`.
- At delete confirmation (and org archive), `retireOrgApp`: revokes app-bound and
  session-minting keys, removes secret bindings, session limits, output setting, app fleet
  limits, placement blocks and app cost budgets, disables and erases secret versions (rows kept),
  closes the incarnation. This also closes a gap that existed before reuse: an old app's keys and
  secrets were inert only because of the registry state.
- Redeploying a deleted name in the same organization opens a new incarnation once the delete
  and repository removal completed (409 before); another organization can never take it. With
  no platform registry the API sweep marks repositories removed at once.
- App-scoped history reads start at the end of the previous incarnation of the name: deployments
  (list, get, cancel, promote), revisions and rollback source, console sessions, session,
  activity, workers and latency, usage window and org usage totals, app logs, log and event
  streams, diagnostics timelines, session timing, costs. Org-wide views keep the whole history.
  The usage report and CSV carry `app_id` (appended column).
- Tests: `TestPgDeletedAppNameIsReusedAsANewIncarnation` (new app_id; old mint key refused
  before and after reuse; secret erased; bindings not carried; old revision 404 and rollback to
  it refused; another org refused) and `TestPgNameReuseWaitsForTheDeleteToComplete` (409 before
  repository removal).

## Held, with reason

- **`release_residue_mib` in benchmark.json.** The residue reaches the control plane only as a
  phase name in this pass. The subsequent Plan 28 slice implements agent → start timeline →
  API → benchmark export and verifies it locally.
  [Plan 28 measurements](plan28-measurements-20261129.md).
- **Plan 25 D4 (`LISTEN/NOTIFY` wake-up).** Not started; the largest remaining M2 item.
- **Control-plane delivery of the gateway link list** was held in this pass and then implemented
  and verified locally. [ADR-120 gateway discovery](adr120-worker-link-core-20261129.md#gateway-discovery-on-epoch-join-2026-11-29-et).
- **`idle_in_transaction_session_timeout`** on the service roles (D2's third part).

## Gates

Results are filled in below from the runs of 2026-11-29.

- `go test -race ./pkg/workerlink`, `./pkg/ingress`: pass.
- `go test -race -run 'WorkerPath|GatewayAndWorkerLink|LinkModeNeeds' ./cmd/sema-app`: pass.
- `go test ./pkg/appregistry` (storage sum incl. pages, missing repository, ECR failure): pass.
- `go test -run 'AdmissionBreaker|DatabaseFailure' ./pkg/directory/appdir`: pass.
- PostgreSQL (`SEMA_TEST_PG`, local dev database): `TestPgDevelopersMintAndRevokeOnlyShortTryAppKeys`,
  `TestPgRegistryPushRefusedPastTheStorageCap`, `TestPgRegistryPushCredentialAndOwnership`,
  `TestPgOrganizationArchiveWaitsForConfirmedCleanup` (now also checks repository queueing),
  `TestPgAdmissionLockStallIsAFastTypedRefusal`, `TestPgCancelledAdmissionStaysACancellation`,
  `TestPgPreparedWorkerEpochLiveOnlyForTheCurrentEpochOfARunningAllocation`: pass.
- Console: `npm run typecheck`, `npm test` (118 pass, incl. 13 new for the test page runner),
  `npm run build`: pass. Demo page checked in the browser pane.
- `terraform validate` (staging): pass. Not applied.
- Full `go test ./pkg/... ./cmd/...` with `SEMA_TEST_PG` (local dev PostgreSQL): exit 1 only from
  the known `pkg/agent` echo source/spec drift (the same 10 FAIL lines as before this work); 32
  packages pass, including every PostgreSQL test in `appdir`, `appapi` and `cmd/sema-app`.
  After the review fixes, `appdir`, `appapi`, `workerlink`, `ingress`, `appregistry` and
  `cmd/sema-app` were rerun with PostgreSQL: all pass.

## Review

A code review of this round found no critical or high defect. Fixed: the circuit breaker no
longer counts a lock wait limit (one hot row) or the client's own deadline or cancellation as a
database failure; a developer can revoke their own try key while the organization archives.
Recorded, not changed: the storage cap is soft (checked at credential issue; ADR-118 now says
so); try keys have no per-person count; a demoted developer's live try keys expire on their own
within 5 minutes; a slow commit past the 2 s statement limit is reported as overloaded even if it
lands (the grant claim's recovery read covers grant admissions only).

Not verified: the test page against a real gateway in a browser (unit-tested runner only), link
mode on the local stack with a Docker replica, and any hosted path.

## Final full run (2026-11-29, after ADR-121)

`SEMA_TEST_PG=<local dev PostgreSQL> go test ./pkg/... ./cmd/...`: exit 1 only from the known
`pkg/agent` echo source/spec drift (same 10 FAIL lines); 32 packages pass. ADR-121 itself was not
separately reviewed by a second agent.

## Takeover review, 2026-11-29 ET

- Migration 0077 now revokes app-bound credentials and erases sealed secrets for apps deleted
  before upgrade. Reuse clears residual settings before validating the new app's secret
  references. Legacy usage rows keep their incarnation ID even when their timestamps predate
  the recorded creation time.
- Cleanup claims a specific retired incarnation in PostgreSQL while removing its repository.
  Concurrent sweeps skip the held claim, and a stale cleanup reference cannot delete the
  successor's repository. New push grants wait for repository cleanup.
- App lifecycle audit entries and app events record `app_id`. Replaying an old deployment
  idempotency key returns a conflict. The console schemas preserve IDs in status and usage data.
- PostgreSQL acceptance verifies retired secrets and mint credentials, the cleanup race,
  revision and deployment isolation, usage IDs across both incarnations, and audit and event IDs.
- The example Echo spec now embeds the current Python fixture, including its optional TLS
  server setup. The fixture digest test records the resulting spec digest.
- The final `go test -timeout 5m -count=1 ./pkg/... ./cmd/...` passed with PostgreSQL 17.
  The Docker-backed prepared fleet ran separately in both transport modes.
  [Worker link evidence](adr120-worker-link-core-20261129.md#docker-backed-websocket-check-2026-11-29-et).
- Console typecheck and production build passed. Vitest reported 118 passes and 26 skips.
