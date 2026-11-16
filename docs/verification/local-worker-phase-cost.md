# Local worker phase cost

2026-11-16, initial OPS-07 slice under [ADR-084](../adr/0084-observed-worker-phase-cost.md).

The W0 join now partitions each fixture worker lifetime into mutually exclusive
intervals. In the test with 100 total worker seconds, the partition was 36
starting, 2 verified warm idle, 30 serving, 8 recycling, 10 in teardown and 14
unresolved. The estimate was 100 seconds at the frozen test hourly rate, with
startup substages retained separately for explanation. The missing-terminating
test moved the tail to unresolved; the missing-terminal test refused the
estimate. The simulated runner suspended each fixture, waited for its EC2
termination, and preserved the directory terminal state before the join.

The real local PostgreSQL operator-release test exposed ordered terminating and
terminal milestones using a simulated provider. The affected Go race suites,
Go vet and staging/hosted-run Python tests passed. No live AWS billing or
teardown timing was measured. The hosted experiment and full-run cost inputs
remain open.
