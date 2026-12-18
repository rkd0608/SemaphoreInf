# RDS Proxy: pinning audit (hardening E19, 2026-12-17)

**Conclusion: not adopted yet.** In front of today's code, RDS Proxy would pin most connections
to one database connection each, which removes the multiplexing it is for. Its other benefit,
faster Multi-AZ failover, is mostly covered by the 180 s member outage grace, during which
sessions ride a failover. The decision is listed for the orchestrator below.

Source for the pinning rules: AWS, "Avoiding pinning an RDS Proxy", PostgreSQL section.

| What the code does | Where | Pins? |
|---|---|---|
| `set_config('lock_timeout'/'statement_timeout', $1, true)` per admission transaction | `admit_pipeline.go`, `admission_function.go` | **yes**: the doc says `set_config(name, value, true)` pins; only `SET LOCAL` inside `BEGIN`/`COMMIT` is exempt |
| `LISTEN app_capacity` (CapacityWakeups, off by default) | `capacity_wakeup.go` | **yes**, but it already uses its own direct connection, which would keep pointing at the instance |
| `pg_advisory_xact_lock` / `_shared` | catalog, queue limits, builds, billing, hosts, artifacts, allocator | no (transaction-level locks are exempt) |
| Session advisory locks (`pg_advisory_lock`) | none found | n/a |
| pgx statement cache (extended protocol, no SQL `PREPARE`) | every pool | not listed as pinning; **unverified**, so measure `DatabaseConnectionsCurrentlySessionPinned` on stage before relying on it |
| `nextval` on serial/identity inserts | several tables | the doc lists sequence functions; whether an implicit default counts is **unverified** |
| statements over 16 KB | migrations at startup | yes, once per process start |

## What adopting it would take

1. Replace the admission timeouts' `set_config(..., true)` with `SET LOCAL lock_timeout = '…'`
   inside the transaction (the values are our own formatted durations, not user input), and
   re-run the admission latency harness.
2. Keep the capacity listener and migrations on a direct DSN to the instance.
3. Add `aws_db_proxy` with IAM auth in Terraform, behind a variable that defaults to off, and
   point `SEMA_APP_DSN` at the proxy endpoint per role.
4. On stage, run the failover drill and watch the pinned-connections metric.

## Decision needed (orchestrator)

Whether to do step 1, a change in the hot admission path, for RDS Proxy now. Today's
connection counts are small: one API host, one controller and two gateways. The recommendation
is to defer until a second API host and more gateways push the instance's connection limit.
