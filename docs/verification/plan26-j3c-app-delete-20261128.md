# Plan 26 J3c: organization app delete with drain and confirmed retirement, local, 2026-11-28

Local build only. No cloud, staging window or new authorization. It implements
[Plan 26](../plan/26-developer-journey.md) J3c and closes the gap that Plan 18 CORE-05e and
CLI-07 called out: the CLI had only the legacy `/v1/apps` delete.

## What was built

- **Migration 0074** adds three columns to `app_org_revision_state`: `delete_requested_at`,
  `deleted_at` and `repository_deleted_at`, with partial indexes for the two queues. It is
  registered in the default migration list and in the 12 test setups that create that table.
- **Store (`pkg/directory/appdir/org_app_delete.go`)**
  - **`DeleteOrgApp`** needs organization management rights (owners and admins). Deploy keys
    and developers cannot delete. The first request does five things, audited once as
    `app.delete_requested`:
    - suspends admission at once;
    - pins the desired revision to the active one;
    - cancels staged deployments;
    - drops queued waiters;
    - records the request.
  - **Repeating the request** neither restarts the drain nor audits again. It finishes the delete
    once nothing remains.
  - **Phases:** `active`, `draining` (live sessions), `cleanup_pending` (workers or allocations
    left), `deleting`, `deleted`. The app is marked deleted, audited as `app.deleted`, **only**
    when no session, replica or allocation of it remains.
  - **`ReconcileOrgAppDeletions`** finishes drained deletes after the client has gone. It runs in
    the API's existing sweeper beside organization archives.
  - **While a delete is in progress,** pause, resume and staging a new revision are refused
    (`ErrOrgConflict`). A deleted app's name is not reused: redeploying it is refused.
- **Repository removal (ADR-118).** A deleted app is queued (`PendingRepositoryDeletions`). The
  sweeper calls the registry's `RemoveRepository` and marks the app done only after the
  repository is gone, so a failure is retried on the next pass.
  - `ECRIssuer.RemoveRepository` force-deletes `<prefix>/<org>/<app>`; an already missing
    repository counts as removed.
  - The local static issuer is a no-op.
  - The staging API role gains `ecr:DeleteRepository` on the run's prefix.
- **API**
  - `DELETE /v1/orgs/{org}/apps/{app}` returns 202 with a `Location` while draining, and 200 once
    deleted.
  - `GET /v1/orgs/{org}/apps/{app}/deletion` reads the phase with app read rights.
- **CLI.** `sema-app app delete` uses the organization route whenever an organization is chosen,
  taking the app name from the project. It shows each phase once ("no new sessions; waiting for N
  live sessions", "stopping N workers", "Deleted …, its workers are stopped and its usage is
  settled") and waits up to `--wait` (default 10 m; 0 returns after the request). Ctrl-C and the
  timeout leave the delete running, and running the command again follows it. `--output json`
  prints the final status.

## Evidence

| Check | Result |
| --- | --- |
| `TestPgOrgAppDeleteDrainsThenConfirmsRetirement` (PostgreSQL 17.6, real gateway, real local worker directory): the lifecycle below | pass |
| `TestPgOrgAppDeleteWithNothingRunningFinishesAtOnce`: an idle app is deleted by the request; a missing app returns `ErrNotFound` | pass |
| `TestPgOrgAppDeleteRouteAndRepositoryRemoval` (HTTP API): a deploy key gets 403; DELETE of an idle app returns 200 `deleted`; GET `/deletion` agrees; a failing registry keeps the repository queued; the next pass removes it exactly once | pass |
| CLI: phase output each once, `--wait 0`, timeout keeps it running, refusal surfaced; `TestPgDeployUploadsWeightsAndDeploysFromTheProject` now ends with `sema-app app delete` (no flags) and confirms `deleted` | pass |
| `ECRIssuer.RemoveRepository`: force delete of the exact repository, missing repository is success, invalid org refused | pass |
| `go test -race` with PostgreSQL, full `pkg/appapi` | pass, 19.4 s |
| `go test -race` with PostgreSQL, full `pkg/directory/appdir` | **1 failure, pre-existing** (below); everything else passes |
| `go test -race ./cmd/sema-app ./pkg/appregistry`; `terraform validate` and `terraform test` (7 of 7) | pass |

The main lifecycle test covers, in order:
- an outsider gets `ErrNotFound`, and a deploy key gets `ErrForbidden`;
- the delete with a live session returns `draining`;
- admission, resume and staging are refused while draining;
- a repeated request keeps the same `requested_at`;
- after the session ends the phase is `cleanup_pending`, and reconcile does nothing while a
  worker remains;
- after the worker's stop is confirmed, reconcile finishes the app as `deleted`;
- the drained session has exactly one usage row;
- redeploying the name is refused;
- the repository-removal queue empties after it is marked done;
- the audit has exactly one `app.delete_requested` and one `app.deleted`.

### Pre-existing failure

`TestPgQuotaWaitsAreAdmittedInArrivalOrder` fails 4 of 5 runs with "first admitted after the
release: c, want b". It fails the same way on the last commit (`e75c4fc`), unpacked with
`git archive` into a scratch folder with none of this work, also 4 of 5 runs. It touches none of
the changed code. It looks related to the Plan 25 admission-order work and belongs to the MVP
reliability track (M2).

## Limits and open items

- **No hosted run.** The ECR delete is tested against a fake. Real-worker drain on EC2 or Nebius,
  provider-terminal confirmation and real repository deletion wait for the staging window (J8).
- **Organization archive does not yet queue its apps' repositories** for removal. It marks apps
  deleted without setting `deleted_at`, so those repositories are not removed.
- **A deleted app's name stays reserved** in its organization. Choosing whether a name can be
  reused, and when, is a product decision.
- **CI or service-key deletes are not supported** (the `manage` right is human-only today).
- **Usage and audit records are kept** after a delete. The retention and purge policy for a
  deleted app's records is not defined.
