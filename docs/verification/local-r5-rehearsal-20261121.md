# Local R5 rehearsal (resilience and soak), 2026-11-21

Local stack only (two gateways, one controller, Docker workers); not staging evidence.
Workloads: [R5 runbook](../plan/22-r5-runbook.md). Harness tests: 70 pass (new
`test_usage_slices.py`, `test_resilience_faults.py`, staging ClickHouse fault test).

| Run | Workloads | Result |
|---|---|---|
| 20261121-2222-1c23 | r5, soak 1800 s | `gateway-restart` 7/7 and `controller-restart` 9/9 pass (incl. the new "warm floor is restored"). Every later workload failed at deploy before its fault: artifact upload HTTP 503, because MinIO refused writes (`XMinioStorageFull`, minimum free drive threshold; the Mac's data volume was 99% full, 4.8 GiB free). Environment failure, not a platform or harness result. Teardown verified |

| 20261121-2229-c766 | r5, soak 1800 s, after freeing disk space (16.3 GiB of re-downloadable Terraform provider caches under `dist/`, unused Docker images and anonymous volumes) | **every gate passes**: gateway-restart 7, controller-restart 9 (warm floor restored), postgres-restart 7, rs-05 7 (31 sessions requested during the 60 s ClickHouse outage all ok; ClickHouse 60 = PostgreSQL 60 after recovery), turn-outage 2, rs-08 10 (600 events, live reader none duplicated, slow reader none missing or duplicated), pl-12 12 (1804 s, usage read in slices: 1799 settled; goroutines, open files, heap and the four controller backlogs level, backlogs 0 at the end), worker-kill 8; teardown verified |

Findings:

- **Report crash (fixed):** a step stored as a bare number (`soak_s`, and CM-09's `churn_s`) crashed
  the per-workload Markdown report (`'int' object has no attribute 'pop'`); gates were unaffected.
  `report.clean_steps`/`step_lines` now accept both; test added.
- **RS-08 did not exercise a cut-off:** the slow reader's only reconnection was its own end; 600
  events (~0.2 MB) fit in the socket buffers, so the API never hit its 10 s write deadline. The
  gates pass but prove only "no silent loss or duplicate across a stall", not "a blocked reader is
  disconnected and resumes". A larger flood or a smaller receive buffer is needed for that.
- `worker-kill` passes locally; it failed on staging in R2 (2/32 after-fault sessions lost), so
  that finding is staging-specific and stays open.
