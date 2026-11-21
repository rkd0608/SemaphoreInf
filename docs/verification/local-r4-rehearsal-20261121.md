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
