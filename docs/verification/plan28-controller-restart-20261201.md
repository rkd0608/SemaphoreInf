# Plan 28 local controller process loss

2026-12-01 ET. Run `QlfnlV` extends the [gateway/worker fault
fixture](plan28-gateway-crash-20261130.md) with controller SIGKILL during a live
session in both dial and link modes. PostgreSQL, MinIO, the compiled CPU workers
and Docker are real. The machine provider remains fixture-owned.

The isolated controller runs the directory allocator and renewal loop from the
Go test binary. Its provider reads the parent's actual local process/container
observations over loopback; unexpected create or terminate calls fail. This is a
bounded existing-allocation check, not qualification of the deployed controller
command, ambiguous create recovery, demand scaling or hosted provider behavior.

Each arm performs these checks on the session already serving after gateway-loss
recovery, pinned to generation 2:

1. A controller subprocess joins as epoch 2 and reconciles the healthy allocation.
   The original epoch-1 allocator must receive `ErrFenced` on release. Useful Echo
   output still arrives on the existing connection.
2. SIGKILL stops the exact controller PID, confirmed by its process wait status.
   Echo output must still arrive before any replacement controller joins.
3. A replacement allocator joins as epoch 3, reconciles without fleet changes, and
   refuses renewal by the killed epoch-2 incarnation. Another Echo must arrive on
   the original connection.

The session ID, start time, gateway epoch, revision, allocation, replica, worker
epoch and generation remain unchanged across the three captured live snapshots.
The replica remains ready with one held session, and usage remains unsettled.
The provider has only its one original create and no termination at this point.
The session subsequently closes once and has one exactly matched usage row.

The fixture then performs its existing worker-loss test. The epoch-3 controller
reconciles that loss, starts a distinct replacement allocation and completes its
operator release. The final receipt requires `state=terminated`,
`inner_cleanup=confirmed`, `release_reason=operator` and the exact epoch-3
controller ID. Repeated sweeps/reconciliations preserve all twelve fault/recovery
session and usage receipts. Killed-worker cleanup remains fixture-owned, with
`inner_cleanup=unobserved` on the lost allocation.

Both modes passed on the first attempt. The wrapper also repeated deploy timing,
WebSocket/SSE comparisons, prepared lifecycle, 98 selected Go cases, 56 load cases
and 165 Python checks. One external Echo load check was explicitly skipped. All
823 source identities matched during and after the run; Python lint/format and
diff whitespace checks passed. No post-run source correction was needed.

Independent cleanup verified eleven allocations/worker PIDs, two gateway PIDs and
two controller PIDs, removed the owned registry/relay, stopped PostgreSQL/MinIO and
settled the registered local job. These are single local fault samples, without
an availability or recovery SLO claim.

The report remains `launch_ready=false`, and its hosted `P28-FAULT` verdict remains
blocked. Corrected RS-01 load, database failover, authenticated-stack acceptance,
real-model tests, remaining adapters and the reviewed costed freeze remain open.
No hosted action, paid run or Q-009 inventory was performed.

- Report: `/private/tmp/p28-controller-loss-a/campaign-report.json`, SHA-256
  `85d7a6af6558e670c651295885ae528a2f35309d0008d692ff630a9ad5149f7f`.
- Raw receipts and logs:
  `/private/tmp/p28-controller-loss-a/sema-public-import-verification.QlfnlV`.
- Source inventory SHA-256:
  `0584068c219b640c2079db9b4b7a6dbd7fbcfee827e46a9d5af87e995b2bf263`.
- Worker/process cleanup SHA-256:
  `34c583d6b21b4fde498622f6f4543a1e52bc6147e2afac40f7dbb9ae3ee8c614`.

Reproduce with the same registered local wrapper:
`SEMA_VERIFY_GO_CACHE=<existing-cache> infra/validation/.venv/bin/python infra/localstack/plan28_campaign.py --run-prepared <new-absolute-scratch>`.
