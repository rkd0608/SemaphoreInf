# Local worker drain and replace, 2026-11-20

Plan 22 piece **P22-C1** ([plan](../plan/22-mvp-backend-and-providers.md)), decision
[ADR-110](../adr/0110-worker-drain-and-replace.md). Built and verified locally: PostgreSQL 16,
the Go race suite, the CLI against a recording HTTP server, and the console test/build
toolchain. No AWS or Nebius run.

## What was built

- `POST /v1/orgs/{org}/workers/{id}/drain?app=` (`deploy:write`, app scope) marks one worker for
  release using the existing compact ledger mark: no new admission, `draining` while sessions
  are held, `retiring` when empty. Idempotent; returns the same receipt.
- `POST /v1/orgs/{org}/workers/{id}/replace?app=` records a pending replacement on the app's
  active revision, and vends 202 immediately. The scaler counts it as one extra desired worker
  and starts it through the normal prepared path; a controller drains the old worker only when a
  different admittable replica of the same revision exists, claiming the pending row first.
- `GET /v1/orgs/{org}/workers/{id}/replacement?app=` returns the latest replacement (404 when
  none).
- Audit rows `worker.release_requested` and `worker.replace_requested` name the actor.
- CLI: `sema-app app drain|replace --org O --name A --worker W` (and `--worker` is refused on
  every other app verb).
- Console: Drain and Replace buttons on worker detail with confirmation, a "replacement pending"
  chip and notice; demo mode drains, records and reads back the same shapes.
- Migration `0066_worker_replacements.sql`: one pending replacement per worker, organization and
  revision index.

## Evidence

```
SEMA_TEST_PG=… go test -count=1 -run 'TestPgDrainOrgWorker|TestPgReplaceStarts' ./pkg/directory/appdir/
--- PASS: TestPgDrainOrgWorkerEndsAfterTheLastSession
--- PASS: TestPgReplaceStartsTheNewWorkerBeforeDrainingTheOld
```

- Drain with one session and a spare slot: a second admission is refused with no capacity, a
  repeated drain returns the first receipt, the replica is `draining`, and a viewer's request is
  403. After the session ends, one scale pass reports `ReleasedOperator: 1`, reconcile reaches
  `stopped`, and exactly one audit row names the worker.
- Replace with one worker: the request is pending and idempotent; the next scale pass starts a
  second worker (one allocation). Before the new replica is ready a reconcile pass drains
  nothing; once both replicas are ready with a passed gateway path, the next reconcile drains the
  old worker, records `done`, and a repeat pass does nothing.
- CLI: drain and replace reach `/v1/orgs/org_fixture/workers/alloc_1/{drain,replace}?app=echo`
  with the bearer credential; `--worker` on `app status` and a drain without `--worker` are
  refused.
- API routes: 202 receipts, 400 on unknown/repeated query parameters, and 404/409/403 mapping.
- Console: `npx tsc --noEmit`, `npx vitest run` (105 passed) and `npm run build` pass, including a
  demo-transport test for drain, replacement idempotency and read-back.

## Limits

- One worker at a time; a whole-revision rolling replacement is the deployment path (ADR-064).
- A replacement at `max_replicas`, or one whose start is refused by quota or capacity, stays
  pending. There is no automatic cancel or timeout yet.
- Draining a worker with a long session keeps it (and its cost) alive until that session ends;
  that is the intended semantics, not an error.
- The console needs the same browser test against a seeded stack as the other screens (D1).
