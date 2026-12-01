# Plan 28 local physical PostgreSQL failover

2026-12-01 ET. Run `y80N3b` passed physical standby promotion during an admitted
session in both dial and link modes. Each arm uses its own disposable PostgreSQL
17.11 primary/standby pair, real MinIO, a compiled prepared CPU worker, Docker and
the durable gateway. The machine provider remains fixture-owned.

The fixture takes a streaming base backup and waits for a synchronous standby.
Primary commits use `remote_apply`; it records a flushed WAL barrier and requires
the standby to replay through it before injection. PostgreSQL documents these
[standby mechanisms](https://www.postgresql.org/docs/17/warm-standby.html) and
[base-backup controls](https://www.postgresql.org/docs/17/app-pgbasebackup.html).
The receipt also checks the cluster system identifier, recovery role and WAL
timeline using [PostgreSQL control-data functions](https://www.postgresql.org/docs/17/functions-info.html).

A fixture TCP endpoint remains at the same address throughout. It closes old
connections and refuses new database connections while the primary is stopped
with immediate shutdown. The existing app WebSocket must still Echo during this
interval. An admission using a previously issued grant must fail without upgrade.
The fixture promotes the standby, observes a new timeline on that same postmaster
and points the endpoint to it. The original API/store pools, gateway and worker
remain running; the parent inspection connection is explicitly reconnected.

| Single local observation | Dial | Link |
| --- | ---: | ---: |
| Endpoint outage, including primary stop and promotion | 244.292 ms | 243.156 ms |
| Old primary / promoted standby timeline | 1 / 2 | 1 / 2 |
| Admission response during outage | HTTP 503 | HTTP 503 |
| Worker / gateway / controller epochs before and after | 1 / 1 / 1 | 1 / 1 / 1 |
| Exactly matched settled sessions | 2 | 2 |

The promoted primary has the same cluster system identifier and retains the
committed marker and original live session. Its physical port and postmaster PID
match the observed prior standby, rather than the stopped primary. Both arms
observed `synchronous_commit=remote_apply`, replication `sync_state=sync`, and
standby replay equal to the captured barrier.

The original session ID, start time, revision, allocation, replica, generation and
gateway epoch stay unchanged across the transition. Echo succeeds before primary
loss, while the database endpoint is unavailable, and after promotion. A fresh
session then serves on the same generation. Both sessions settle exactly once;
three subsequent sweeps/reconciliations preserve their complete usage receipts.
Current-controller operator release requires provider-confirmed termination and
`inner_cleanup=confirmed`.

Test-schema teardown now opens a fresh connection through the same endpoint, so
it can drop its owned schema after a primary transition. Private database
directories are registered before startup and their real postmaster PIDs after
startup. The outer wrapper independently requires those PIDs to be absent and
their postmaster PID files gone before settling the job.

Both arms passed on the first full attempt. The wrapper repeated delivery,
WebSocket/SSE, gateway/controller/worker faults, corrected RS-01 and prepared
lifecycle checks, plus 98 selected Go cases, 56 load cases and 200 Python checks.
One external Echo load check was explicitly skipped. All 832 source identities
matched during and after the run. Lint, formatting and diff checks passed.
Cleanup verified 19 workers, two gateway processes, two controllers, two load
clients, four private database directories/postmasters and the owned
registry/relay and PostgreSQL/MinIO services. The registered local job settled.

This is a short local outage with explicit connection resets. It does not measure
DNS propagation, silent Linux TCP blackholes or lease-expiring outages; see the
separate [ADR-116 pool boundary](../adr/0116-bounded-database-pools.md). The hosted
RDS primary-transition receipt and authenticated-stack database workload remain
open. The campaign retains `launch_ready=false` and a blocked hosted `P28-FAULT`
verdict. No hosted action, paid run or Q-009 inventory was performed.

- Report: `/private/tmp/p28-database-failover-a/campaign-report.json`, SHA-256
  `9f6a29314abbc100ddf223f5eeee1ad90d6da428bb0ffb8e7b294df49aad952d`.
- Raw lineage, replication controls, usage and logs:
  `/private/tmp/p28-database-failover-a/sema-public-import-verification.y80N3b`.
- Source inventory SHA-256:
  `cc246501bbfe3ed22f10113bb28276a8b7fb7a6f867ddb597522a699bbf606c4`.
- Worker/process cleanup SHA-256:
  `a24caba59ca1206d9fc8b4e2b99b21513ba8d610b8df77759d2566a23b78dd58`.
- Private database resource records SHA-256:
  `d04b4d89dfcad071190efcf8993cf1a0950a2e71a43b45b5aa7b8a4d3978e076`.

Reproduce with the registered local wrapper:
`SEMA_VERIFY_GO_CACHE=<existing-cache> infra/validation/.venv/bin/python infra/localstack/plan28_campaign.py --run-prepared <new-absolute-scratch>`.
