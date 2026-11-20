# Local cost attribution and spend budgets, 2026-11-20

Plan 22 piece **P22-A5** ([plan](../plan/22-mvp-backend-and-providers.md)), decision
[ADR-108](../adr/0108-cost-attribution.md). Built and verified locally only: PostgreSQL 16,
ClickHouse 24 in the dev stack and the console test/build toolchain on this Mac. No AWS or
Nebius run, no provider invoice, no GPU.

## What was built

- **Attribution** (`pkg/directory/appdir/costs.go`). A worker's billed interval is
  `[created_at, updated_at)` in the allocation ledger when the state is terminal, else
  `[created_at, clock_timestamp())`. Its price is the allocation's frozen reservation
  (`hourly_cost_micros`, written before any create call). The interval is clipped to the read
  window and walked in wall-clock minutes; each minute is split equally among the settled
  sessions (`app_usage`) overlapping it, and a minute with no session is idle warm cost.
  Session plus idle equals billed for every row by construction. Integer micro-units; a final
  micro remainder goes to the last minute so the buckets sum exactly.
- **Reads**. `GET /v1/orgs/{org}/costs?window=1h|6h|24h|7d|30d&app=` returns totals, per-app and
  revision groups, and the budget. Organization-scoped `apps:read`; app-scoped keys stay in
  their app; another organization's owner gets 404. `GET /v1/orgs/{org}/costs/budget` and
  `PUT` (owner/admin; developer and viewer refused) set a monthly limit with an alert
  percentage.
- **Budgets and alerts**. Migration `0065_cost_attribution.sql` adds `app_org_cost_budgets`
  (organization-wide or per app, monthly, alert percentage, already-alerted period and level)
  and guarded indexes. Every controller checks budgets once a minute
  (`cmd/sema-app/cost_budgets.go`); crossing the alert percentage or the limit writes one
  `cost.budget` outbox event, claimed atomically with `UPDATE … WHERE alerted_period<>… OR
  alerted_percent<…`, so restarts and concurrent controllers never repeat it. The event rides
  the existing live stream, activity list and ClickHouse shipment. Alerts do not block
  creation.
- **Console**. The approved Usage mockup's spend half: billed, serving, idle warm and
  per-session-minute KPIs; cost by app and revision; monthly budget with a meter and a
  set/change form. Demo mode serves the same shapes and the same invariant.

## Evidence

```
SEMA_TEST_PG=… go test -count=1 -v -run 'TestCost|TestPgConsoleCosts|TestPgCostBudget' ./pkg/directory/appdir/
--- PASS: TestCostAttributionSplitsMinutesBetweenSessions
--- PASS: TestCostAttributionDividesConcurrentMinutes
--- PASS: TestCostAttributionClipsToTheWindowAndCountsUnpriced
--- PASS: TestPgConsoleCostsAddUpAndStayInOneOrganization
--- PASS: TestPgCostBudgetAlertsOncePerLevelAndPeriod
```

- Hour at $3.60 with ten served minutes: billed 3,600,000 micros, serving 600,000, idle
  3,000,000, session minutes 10 — the parts sum to the billed total.
- One minute with two concurrent sessions: 60,000 micros split to 30,000 per session-minute,
  idle 0.
- Window clipping and an unpriced worker are counted, not priced, and still report worker and
  GPU seconds.
- PostgreSQL: 3,600,000 billed on two workers (one unpriced), a foreign owner gets 404, an
  unknown window is 400; the budget crosses 80% at exactly 3.6M and alerts once, a second pass
  writes nothing, a lowered limit alerts again at 100%, and a viewer's write is 403.
- `go test -race -count=1 ./...` with PostgreSQL and ClickHouse: all packages pass.
- `golangci-lint run --new-from-rev=HEAD ./...`: 0 issues.
- Console: `npx tsc --noEmit`, `npx vitest run` (102 passed) and `npm run build` pass, including
  a demo-transport test that asserts the same session + idle = billed invariant on every group
  and window.

## Limits

- These are elapsed-time estimates at declared prices, as ADR-084 already states; provider
  minimum charges, storage, network, control-plane and reserved capacity are outside the number.
- Budget alerts are in-band (outbox/live stream/console/activity). Email or pager delivery and
  enforcement are separate decisions.
- Cost is derived on read, bounded to 31 days and 200 groups. A very large ledger needs a
  rollup table; we have not measured that.
- The "acceptance run against a load client on real GPUs" that A4 also carries is still open and
  needs an approved live run.
