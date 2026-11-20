# Local cold start by step, 2026-11-20

Plan 22 pieces **P22-A2** and **P22-A4** ([plan](../plan/22-mvp-backend-and-providers.md)),
decision [ADR-109](../adr/0109-cold-start-by-step.md). Built and verified locally only:
PostgreSQL 16 in the dev stack, the Go race suite and the console test/build toolchain. No AWS or
Nebius run and no GPU.

## What was built

- `GET /v1/orgs/{org}/cold-start?window=1h|6h|24h|7d|30d&app=` returns the launches that started
  in the window, the per-step count, median and p95, and the whole launch's p50/p95 from intent to
  the first gateway-path admission. Organization `apps:read`; app-scoped keys stay in their app;
  another organization's owner gets 404; an unknown window is 400.
- `ConsoleWorker.launch` carries the same milestone list on a worker's detail read, so the
  per-worker view cannot disagree with the app aggregate. A schema without the timeline tables
  returns no launch instead of failing the read.
- Console: a Cold start card on the app Overview (24h or 7 days) with step, workers, median and
  p95, and admittable p50 in the header; a Cold start card on Worker detail with step time and
  time since intent. Demo mode serves the same shapes and the same step order.

## Evidence

```
SEMA_TEST_PG=… go test -count=1 -run 'TestColdStart|TestPgConsoleColdStart' ./pkg/directory/appdir/
--- PASS: TestColdStartStepsAreOrderedAndMediansAreNearestRank
--- PASS: TestPgConsoleColdStartAggregatesLaunchMilestones
```

- One launch with intent at t0: provider running +30 s, agent joined +60 s, artifact verified
  +30 s, replica claimed +10 s, gateway path +70 s; the aggregate reports exactly those deltas,
  one count each, and 200 s intent-to-admittable.
- Step order is the fixed narrative even when map iteration would differ; nearest-rank p50 of
  `{10,20,30}` is 20 and p95 is 30; an empty set has no median rather than zero.
- The same worker's detail read returns five milestones, and an unknown window is refused.
- Console: `npx tsc --noEmit`, `npx vitest run` (104 passed) and `npm run build` pass, including a
  demo-transport test for step order, counts, p95 ≥ p50 and worker detail.
- `go test -race -count=1 ./...` with PostgreSQL and ClickHouse: all packages pass.
- `golangci-lint run --new-from-rev=HEAD ./...`: 0 issues.

## Limits

- These are launch milestones, not a wall-clock trace of every phase. Recycle steps (stop,
  baseline, replace, application start) live on the replica timeline and are not in this read.
- A launch that never reached a gateway path contributes its steps but not the whole-launch
  p50/p95.
- The read is bounded to 500 launches and 30 days; a much larger ledger would need a rollup.
- The load-run comparison on real GPUs is still open and needs an approved live run.
