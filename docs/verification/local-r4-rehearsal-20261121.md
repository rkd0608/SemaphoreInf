# Local R4 rehearsal (CM-01..09), 2026-11-21

Local stack only (two gateways, one controller, Docker workers); not staging evidence.

| Run | Workloads | Result |
|---|---|---|
| 20261121-1816-de51 | r4, churn 600 s | CM-01 8/8, CM-02 9/9, CM-04 9/9, CM-05 7/7, CM-08 4/4, CM-09 8/8 pass; **CM-03 8/9**; CM-06 and CM-07 crashed (harness read `/workers` as a list; it is `{"workers": [...]}`); teardown verified |
| 20261121-1838-d586 | cm-06, cm-07 after the fix | CM-06 7/7, CM-07 12/12 pass; teardown verified |

## Open finding: CM-03 waiter fairness

Six sessions 1.5 s apart on one slot (two gateways). All were served, but not oldest first:

| index | requested | admitted | queue ms | client capacity retries |
|---|---|---|---|---|
| 0 | 13:18:57.455 | 13:18:57.519 | 64 | 0 |
| 1 | 13:18:58.955 | 13:19:07.800 | 8845 | 1 |
| 2 | 13:19:00.456 | 13:19:02.667 | 2212 | 0 |
| 3 | 13:19:01.960 | 13:19:18.252 | 16292 | 3 |
| 4 | 13:19:03.461 | 13:19:25.107 | 21646 | 4 |
| 5 | 13:19:04.962 | 13:19:12.899 | 7937 | 1 |

Waiter 1 was refused for capacity and retried by the client while waiter 2, 1.5 s younger, was
queued and took the freed slot. Not yet diagnosed (unverified hypothesis: one gateway refuses
while the other queues, or the refusal path bypasses the fair-waiter order of migration 0054).
The gate is kept as written; evidence in `dist/localstack/runs/20261121-1816-de51/cm-03-fairness`.

### Diagnosis (2026-11-21, from code and the run's timings; gateway logs hold no refusal lines)

Neither hypothesis holds. The cause is ADR-090 rule 2 as built in
`pkg/directory/appdir/admission_wait.go`: with every slot held and nothing coming (here
`max_replicas: 1`, `recycle: reuse`, so no replica is ever starting), `observe` refuses a
waiter with `capacity_busy` about 3.0-3.5 s after it starts waiting (`--scale-reaction`, default
3 s), whatever the client's `max_wait_ms`. CM-03 holds each slot for 5 s, longer than that
window, so every waiter that arrives more than ~3 s before the slot frees is refused and
retries after `Retry-After`, losing its place:

- waiter 1 asked at 58.955, was refused near 01.96; session 0 freed the slot at 02.52;
  waiter 2 (asked 00.456, still inside its window) took it at 02.667;
- among waiters still queued, the oldest won each time (waiter 2 over 3 at 02.52), so the
  waiter-row order itself held.

So the gate as written conflicts with ADR-090: the platform promises FIFO only among sessions
still waiting, not across a refusal and client retry. Two ways forward (user decision):
(a) keep ADR-090 and change the workload so the slot frees inside the reaction window
(e.g. 2 s sessions, 0.5 s arrivals), which tests the invariant the matrix names ("old waiter +
new arrival on free slot"); or (b) amend ADR-090 so a client that sets `max_wait_ms` waits in
line up to it even with nothing coming, as the organization-quota path already does.
Observability gap found: refusals are not logged by the gateway and the load report keeps only a
retry count, not each refusal's code and `Retry-After`.

## Fix and reruns (2026-11-21, user decision: amend ADR-090)

[ADR-090 amendment](../adr/0090-capacity-aware-admission.md): a session that states a deadline
waits in line for a busy slot up to it; a grant's expiry is judged when it is presented;
refusals are logged by the gateway and recorded per refusal by the load generator.

| Run | Workloads | Result |
|---|---|---|
| 20261121-1900-d2bd | cm-03, cm-04, cm-05 after the admission change | all gates pass; CM-03 admitted oldest first with 0 retries (queue 0.06, 3.6, 7.2, 10.9, 14.5, 18.1 s). CM-05 gates passed but A-flood showed 2/8 `HTTP 401`: those sessions waited 60 s in line and their 60 s grants expired (gateway log `admission refused ... waited_ms=60026 error="invalid or unavailable session grant"`); teardown verified |
| 20261121-1908-335b | cm-03, cm-04, cm-05 after the grant-expiry fix | all gates pass; CM-03 oldest first, 0 retries; CM-04 15 ok + 9 `generator_limited` (as before the change), 0 capacity retries (was 30); CM-05 A-flood 8/8 ok, longest wait 70.9 s past grant expiry, B 6/6 ok; teardown verified |

Tests (job wrapper, PostgreSQL 17, `-race`): `pkg/directory/appdir` (new
`TestPgAdmissionWithClientDeadlineWaitsForABusySlot`,
`TestPgAdmissionBusyAtTheClientsDeadlineSaysBusy`,
`TestPgCapacityWaitsWithDeadlineAreAdmittedInArrivalOrder`,
`TestPgGrantPresentedInTimeIsAdmittedAfterItsExpiry`, each seen failing first), `pkg/gateway`
(`TestAdmissionRefusalsAreLogged`), `pkg/loadtest`, `pkg/sessionclient`, `pkg/appcontrol`,
`pkg/appapi`, `cmd/sema-app`: all pass. Not rerun locally after this change: CM-01, CM-02,
CM-06..CM-09.

## Full local R4 after the fix

| Run | Workloads | Result |
|---|---|---|
| 20261121-1932-6388 | r4 (CM-01..09), churn 600 s | **every gate passes**: CM-01, CM-02 (both gateways admitted), CM-03 (oldest first), CM-04, CM-05, CM-06, CM-07, CM-08, CM-09 (goroutines, open files and heap stable over 800 sessions); teardown verified |

Local stack only; not staging evidence.
