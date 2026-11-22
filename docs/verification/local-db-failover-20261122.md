# Database failover recovery (RS-04 finding), 2026-11-22

Fix for the R5 staging finding ([ADR-116](../adr/0116-bounded-database-pools.md)). Local only;
not staging evidence.

Reproduction: `pkg/pgpool` `TestBlackholedDatabaseFailsFastAndRecovers`, run on Linux in Docker
(PostgreSQL 17.6 container plus a runner with NET_ADMIN; iptables drops PostgreSQL's replies,
as when the old primary is gone). Background queries carry no deadline, as the platform's loops.

| Pool | Result |
|---|---|
| pgx defaults (today's `pgxpool.New`) | **fail**: a query still waits after 30 s (and after 60 s with replies or sends dropped) |
| `pgpool.New` | **pass**: 10 in-flight queries fail after 15.4 s (TCP user timeout), 2 queued by 25.5 s (connect timeout); the pool serves again after the database answers |

A first version without ping-and-reset passed only at 41-52 s (each caller pinged the dead idle
connections one by one); one failed ping now resets the pool. Dropping on OUTPUT instead of
INPUT made the local kernel refuse the sends and slowed TCP's give-up to 42 s; INPUT is the
faithful model.

Suites: `pkg/pgpool` unit tests; full Go race suite under the job wrapper, 31 packages pass,
cleanup confirmed; harness 72 tests pass (new: a load whose usage read failed is recorded and
judged). The local stack's `postgres-restart` was not rerun: a container restart resets
connections and does not show the hang; the blackhole test is the faithful local check. The
proof on AWS is an R5 rerun.
