# Plan 29 M1 — Managed deployment operation contract

2026-12-03 ET. Contract under [Plan 29](29-managed-deployment-and-agent-runtime-design.md).
The first supplied-digest slice runs on the local organization API.

## Local supplied-digest slice

Run the standard PostgreSQL-backed `sema-app api --local-organizations` with the normal migrations
and local CPU rollout agent. Submit to `POST /v1/orgs/{org}/apps/{app}/deploy-operations` with the
existing deployment JSON's `spec`, `image_proof` and optional `secret_versions`. The spec must
be an artifact-free CPU WebSocket app and have the exact image proof. Send an `Idempotency-Key` stable for
these inputs. Wait on the returned `Location` with app-read authority, or use the same key and
body to recover a lost submission response. Use `POST {Location}/cancel` to cancel a pending
change, with deployment-write authority. A successful result includes the serving revision and
session path. Get a fresh session grant using the [reference-client flow](../../apps/clients/README.md).

The submit transaction creates the parent and performs the existing initial-deploy or stage
transaction together. This path needs no queued external work or runner lease. The normal
API sweeper reconciles it under the organization and app locks, with a two-minute readiness
deadline. An unchanged app succeeds when its own ready revision is serving, even with every
slot occupied. A changed app succeeds when the existing readiness gate allows the exact rollout
to commit. Late cancellation reports `already_committed`; superseded or revoked attempts cannot
move traffic. The reconciler uses current membership or an unexpired, unrevoked service key.
An initial create is already committed at acceptance and can later fail readiness.

The PostgreSQL 17.11 integration fixture passed with Go's race detector on 2026-12-03 ET. It
checks retries across API and pool replacement,
same-key conflicts and concurrent replay, in-progress conflicts, foreign access, cancellation,
legacy supersession, service-key revocation, and readiness-based promotion. Two local
WebSocket backends return distinct replies through the real gateway, including after a revision
change while the old connection stays pinned. The fixture verifies the pinned image identity on
the directory claim and controls replica readiness itself. The current evidence covers
operation state, exact-revision readiness and traffic, with hosted/OCI execution qualification
still open. [Integration test](../../pkg/appapi/managed_deployments_test.go).

Ordinary CLI orchestration belongs to M4. Remote source execution, weight preparation,
hosted rollout and SDK work retain their separate milestones below and in Plan 29.

## Authority and ordering

| Existing authority | What it owns today | Managed deployment use |
| --- | --- | --- |
| [CLI deploy](../../cmd/sema-app/deploy.go) and [image publication](../../cmd/sema-app/image.go) | The CLI builds/pushes, transfers weights, submits `PUT` and polls app status. `PUT` creates the first revision or returns an identical active release. A changed release must stage separately. | Accept local build output or an existing digest. The managed operation owns orchestration after submission and waits on its own revision. |
| [Registry push](../../pkg/appapi/registry_push.go) and [ADR-118](../adr/0118-platform-registry-push.md) | Scoped, expiring push credentials, repository ownership and storage rules. An image proof binds the resolved manifest and config to the spec. | Keep the existing registry/checks. A build job owns build attempts and publication reconciliation. The parent records one verified result and keeps a retention reference. |
| [Artifact upload](../../pkg/appartifact/object_upload.go) and [public import](../../pkg/directory/appdir/artifact_imports.go) | Upload state and committed manifests are addressed by digest under org and app. Import owns durable jobs, lease/attempt fencing, cancellation and deduplication by request and app identity. | Track a manifest ID or attach to the existing import. Treat existing import jobs and committed bytes as shareable. Keep an explicit retention reference during the operation. |
| [Preparation](../../pkg/directory/appdir/artifact_preparation.go) and [placement copies](../../pkg/directory/appdir/placement_artifacts.go) | Preparation is keyed by revision and requires that revision to be active or desired. It leases an expiring job and preserves a completed receipt. Placement copies hold a separate verified destination identity. | Create or stage the exact revision before enrolling revision-bound preparation. Reconcile that receipt and the selected placement copy independently. Stage before allocating the expensive worker where the placement supports it. |
| [Revision and rollout transactions](../../pkg/directory/appdir/deployments.go), [first deploy](../../pkg/directory/appdir/organizations.go) and [app incarnations](../adr/0121-app-incarnation-id.md) | Active and desired pointers, candidate readiness, promotion/cancel/rollback, current incarnation, delete and repository retirement. First deploy sets active and desired together. | Keep these as the only traffic authority. Reuse their transaction logic inside the managed execution path. Store each immutable link before proceeding. |

The existing `dep_…` rollout record begins when a candidate exists. Use a separate parent operation
because remote build and artifact acquisition can start before any revision exists. The parent may
reference no rollout child for first deploy or unchanged input. Its worker is a reconciler over durable
state. Build workers, import workers, the preparer, rollout and the placement controller retain their
own authority. One durable parent record and its stage intents are sufficient for the initial design.
Use the existing Postgres locking and lease approach before considering a queue service.

## Submission, identity and permissions

- Provisional API: `POST /v1/orgs/{org}/apps/{app}/deploy-operations` returns `202` with
  `Location`; `GET …/{operation}` returns its current state; `POST …/{operation}/cancel` records
  cancellation. Use a distinct operation ID from the rollout child. Display the CLI status/follow
  command and operation ID after acceptance. Use the existing deployment write and scoped app
  checks for submission and cancellation, and app-read checks for status. Never surface provider
  identifiers or child status outside the right tenant scope. An upload grant alone cannot submit,
  promote or cancel a deployment.
- A durable claim on `(org_id, operation_key)` stores the app, the request schema version and a
  canonical request hash. Retrying under current authorization with the same key and request returns
  the same operation, including terminal failure. A changed request or target under that key returns
  `409 operation_key_conflict`. Keep the client-generated key and request identity before the first
  request, so it can resolve a lost response. Publish a replay window in the API contract and retain
  the key identity through that window. Use a non-reusable tombstone when compacting history. A
  retired key returns an explicit expiry; the CLI never substitutes a fresh key automatically.
- Hash the canonical app spec template, exactly one source snapshot or image identity, platform and
  build settings, immutable secret-version references, artifact manifest and selected source, target
  scope and rollout policy. Resolve tag or branch references to immutable inputs before acceptance.
  Exclude grants, expiring credentials, actor token, UI flags and wait deadlines. Store the resolved
  image/proof and the final spec digest separately. Compare releases by final spec digest, verified
  image identity, manifest digest and resolved secret versions. The request hash identifies intent.
- Record the initiating actor and the authorized scope without retaining the caller's bearer token.
  A server executor consumes that scope for this operation only. Recheck org/app state and the
  initiator's deployment authority before issuing fresh build access or committing a release mutation,
  including initial creation, staging and promotion. Token expiry alone ends the client credential,
  while membership/key revocation or scope loss prevents the next privileged step. Cleanup uses
  service authority tied to the previously recorded child; it can continue after revocation.
- For an existing app, bind `app_id` at acceptance and compare it at every mutating boundary. For a
  first deploy, record the expected unclaimed or fully retired name state (including the retired ID
  when present). This is a parent processing claim, not an app incarnation. Bind the actual `app_id`
  and first revision in the same transaction that creates them, after checking the name and lifecycle
  expectation again. A legacy create, delete or recreation wins according to the existing lifecycle
  transaction; a managed operation that lost the race fails `target_changed`. Never rebind it by name.
  A new key and fresh request are required for a new incarnation. Org-wide audit history can retain
  the old record; a new app-bound key cannot read or drive it.
- Before M2 issues a write grant, define how the lifecycle authority tracks outstanding writer
  leases for name-keyed repositories and artifact prefixes. Fence old results at commit and let
  retirement wait for grant expiry or verified revocation before releasing a reusable destination.
  Keep matching artifacts pinned against retention while an operation can still use them. Revalidate
  any pre-creation import before binding its result to the first revision.

## Execution and reconciliation

Use one nonterminal managed operation per app target for the first slice. A different intent while
one holds the target returns an authorized `operation_in_progress` response with its ID. An existing
legacy candidate blocks the managed stage. Capture the expected active revision and desired state;
recheck them under the organization/app locks at create or stage. Managed stage may only install a
candidate from the observed baseline and never supersedes a legacy candidate. A legacy or operator
change can still win later; if the rollout child is superseded or the baseline changes, close the
managed operation with a precise outcome. The old serving revision stays available while a candidate
warms. If overlap cannot fit, publish `capacity_wait` with a deadline; never drain the old revision
as an implicit fallback.

```text
queued -> running -> succeeded | failed
   |         |
   +---------+-> cancelling -> cancelled
```

The operation has a current stage, a stable reason code, timestamps, retry/deadline information and
an immutable result once terminal. `awaiting_upload`, `capacity_wait` and `reconciling` are stage
reasons, so a restarted client can tell what can advance. Expose target/candidate revision, current
desired/active IDs, revision readiness, session endpoint and placement preparation separately. An
operation succeeds once its own exact release is ready and serving, even if all ready slots are
busy at readback. Existing session pinning is still determined by admission. Historical success
stays successful if another revision takes traffic later. Track operation outcome separately from
resource cleanup (`pending`, `complete`, or `needs_attention`) and first useful output measurement.
An earlier rollout child with a committed promotion receipt proves its historical result even if
the current active revision changes before the parent next polls.

Workers claim a bounded lease with a monotonically increasing fence. Persist stage intent, inputs,
and a stable child correlation key before making an external call. Finishing a stage requires the
current fence and expected stage version. When a child is committed in the same database, commit its
link within the transaction where feasible. Use the existing stage request key or an immutable
receipt to recover other lost replies. For an external create, reconcile by its caller-provided key
or a unique deterministic identity and verify ownership and output. A known unperformed operation
can retry within its bound. An ambiguous operation lacking safe readback stays `reconciling` until
its deadline, then becomes `failed/outcome_unknown` with retained ownership and a cleanup exception.
It must neither start a second external write nor release resources based on elapsed time alone.
A later request can proceed only where the authoritative lifecycle/retention records can isolate
its resources from the uncertain attempt. Surface a reconciliation hold on the affected target
when isolation cannot be established.

| Stage | Parent intent and committed result |
| --- | --- |
| Source/image | Persist the expected source digest and target architecture. Wait for the verified snapshot receipt, or verify the immutable supplied image. For a remote build, link one build job. Publication adopts a result only after checking the job's unique immutable tag, registry digest, config, platform and app ownership. Resolve an ambiguous push by that identity before renewing publication authority. |
| Weights | Wait for the expected manifest ID and completed verification, or link the matching import job. Upload can resume using fresh grants; the server reports which client-owned bytes are still required. Completed, matching bytes remain eligible for reuse. |
| Release | Verify image and weight authority through the existing validation path before the release transaction. Match an identical active revision, atomically create an initial revision, or stage one changed revision. Use a deterministic child rollout key and persist the baseline and returned revision. |
| Preparation | Read and compare the active/desired revision, spec, image, artifact and placement. Reuse a matching completed preparation receipt; wait for an active job or enroll an expired unfinished job through the same authority. Recheck the placement copy before allocation. For artifact-free revisions, preparation has an explicit skipped result. |
| Readiness and commit | Wait on the chosen revision's current ingress readiness. For rollout, check parent fence, cancellation, baseline, app scope and child-stage eligibility in the same DB transaction as traffic promotion. Persist that commit and the exact revision. For first deploy, publication to active/desired occurs at create; readiness is a subsequent outcome. For identical deploy, record the ready serving revision under the same lock used to settle cancellation. |

### Exact preparation reuse

**2026-12-08 measurement addition:** the private delivery cohort also retains actual CLI
PUT-payload/acknowledgement counts through `artifact upload --report`. An already complete
offset alone no longer proves zero transfer. [Local receipt scope](../verification/plan28-upload-receipts-20261208.md).

The [hosted pilot](../verification/semafore-pilot-20261202.md#retained-cpu-pilot-follow-up) received HTTP 409
when it requested enrollment for an already prepared active revision. The preparation POST now accepts
`reuse_prepared: true`. Under the existing revision lock, the server returns HTTP 200 and the original
completed receipt only if the organization, app, active or desired revision, spec and artifact match.
The current revision's exact image is validated by the same preparation authority. The receipt has
`prepared_at` and carries no fresh token. A new job returns HTTP 201. A live unfinished job, mismatched
receipt or ineligible revision preserves its existing refusal.

The local and staging operator paths request reuse, skip re-preparing an exact completed receipt,
and record the reused revision and artifact. The private delivery cohort checks that receipt before
measuring the unchanged reply. Placement still independently requires the exact retained copy where
the destination needs one. The local placement test checks that a matching copy is reused and mismatches
or retiring copies remain ineligible. The [PostgreSQL regression](../../pkg/appapi/artifact_preparation_test.go)
checks the original receipt after job expiry, refusal of a mismatched receipt and the live-job conflict.
The [operator script regression](../../infra/localstack/tests/test_staging_target.py) checks that reuse
skips the preparation command. The corrected hosted cohort still needs a paid rerun.

## Cancellation and failure ownership

Client disconnect, Ctrl-C and a local wait deadline end the wait. Cancellation is a separate
authorized request. While holding the parent and app locks, cancellation or the traffic commit
wins. If cancellation wins before commit, fence scheduling and promotion, request cancellation for
the exclusive build job, and cancel only the exact staged rollout if still owned. Release the
parent's claims after recording the cleanup owner. An attached import, completed upload, shared
image or verified copy survives detachment subject to its existing retention policy. Child
cancellation must be precise; delete-by-name is unsafe. If the build might already have published,
reconcile the immutable result and apply retention. A timed-out stop can end as cancelled with a
visible `cleanup.needs_attention` after the parent is guaranteed incapable of committing traffic.

Promotion and first-deploy creation are the commit boundaries. If either wins, cancellation
returns `409 already_committed` and the authoritative revision; the operation can still be awaiting
readiness after first creation. A repeat cancel on a cancelling/cancelled operation returns the
existing result. An identical-deploy operation becomes non-cancellable at the ready result commit.
Cancellation never rolls back a committed release. A failed initial startup leaves a visible app
revision with failed readiness and no implied usable endpoint. Updates and deletion remain explicit
existing operations. A failed changed rollout cancels its exact candidate and leaves the prior
active revision in service if it is healthy.

## Fault matrix and executable acceptance

| Injected boundary | Observable result | Owner and acceptance check |
| --- | --- | --- |
| Request interrupted before/after parent commit; CLI exits during wait | Same key discovers one operation; no cancellation from disconnect | API and CLI; assert one operation, build and release after reconnect |
| Duplicate and changed submissions under the same key | Same payload returns same ID; changed payload returns `operation_key_conflict` | API transaction; race two callers and verify each result and audit scope |
| Controller dies after recording intent, after child creation, or after commit but before reply | Replacement adopts child/commit or shows `reconciling`; stale executor cannot settle | Parent reconciler; interrupt at each write boundary and count exactly one authoritative child/revision |
| Build worker dies before publish, after push, or during cleanup | Bounded retry for known no-push; verified digest adoption after push; ambiguous publication reports unknown | Build authority; withhold reply and verify exact digest, one publication intent and fenced result |
| Cancellation races child completion or promotion | Pre-commit cancellation prevents release; commit-first returns `already_committed`; shared artifacts stay reusable | Parent and rollout locks; test both orderings and inspect traffic and cleanup |
| Two deployments or a manual change overlap | One managed owner; legacy stage before managed stage blocks it; superseded managed candidate never promotes | Parent and rollout; verify candidate/active IDs, old session continuity and no unrelated candidate cancellation |
| Candidate stale, unready, placement blocked or startup fails | Stage reason/deadline or bounded failure; no promotion on a stale success receipt | Rollout/placement; verify exact desired revision, readiness fence, new-admission revision and retained existing session |
| Delete or archive during preparation; recreate same name | Old scope fails, no old writes to new incarnation, cleanup references old IDs | App lifecycle and child owners; late completion and late promotion refuse; new incarnation stays usable |
| Completed preparation reenrolled, or copy made unavailable after a receipt | Matching receipt reused; concurrent pending observed; mismatched/unavailable copy visibly blocks | Preparation/placement; test the hosted conflict shape locally before the M3 hosted cohort |
| Actor revoked while remote work runs | Next privileged mutation refuses; scoped cleanup remains possible | Authorization and reconciler; revoke before credential renewal, stage and promotion |

The local slice exercises the initial-create cancellation boundary, single running operation and
actor revalidation. [ADR-124](../adr/0124-remote-build-execution.md) specifies M2's pre-revision
source/registry/upload retirement and build isolation, storage, network limits, logs and cache.
Implement those controls before enabling the remote source path. M3 must resolve the preparation
conflict against the real receipt. M4 must exercise hosted continuity and exact usage joins.
