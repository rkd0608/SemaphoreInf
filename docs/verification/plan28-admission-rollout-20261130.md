# Plan 28 admission pressure, rollout pinning and database failover evidence

2026-11-30 ET. The campaign's local load adapter runs the PostgreSQL waiter
storm, typed refusal and breaker checks, and the WebSocket rollout fixture.
It requires unskipped Go test passes and positive measurements before it
records a local `P28-LOAD` pass. It retains the raw observations and their
digests. Hosted verdicts and launch readiness stay blocked.

## Admission

The gateway encodes overload as HTTP 503 with the public code `overloaded`,
a one-second `Retry-After` and a bounded error body. The same contract covers
admission shedding and database time limits. Internal timeout details remain
available to the admission tests. The Go and browser clients preserve the code
and retry hint so load reports can distinguish overload from generic edge
unavailability.

A disposable PostgreSQL trigger stalls the replica update, exercising the real
admission transaction's statement limit. Five typed statement timeouts open the
breaker. After removing the stall, the open breaker still refuses one new
admission. At cooldown, the probe and another admission succeed, and the held
count returns to zero. The PostgreSQL lock-stall test separately verifies the
typed database timeout and successful admission once the lock is released.

The waiter storm uses 0, 500, 2,000 and 5,000 waiters around one held slot,
a 10-second gateway lease and a 10-connection admission pool. The gate requires
positive lease samples, no renew failures or fencing, renewal p99 below a
third of the lease TTL, no excess admissions and the highest-tier transaction
rate within twice the 500-waiter rate. At the highest tier it also requires
both overload shedding and wait-expiry outcomes. These are the existing
harness's short observation windows. The 120-second Plan 25 storm and hosted
admission qualification remain separate gates.

## Rollout

The local fixture exchanges data on the original WebSocket after promotion
and on the promoted WebSocket after rollback. Fresh sessions reach the
currently active revision. The test joins three client-observed session IDs
to distinct settled usage rows, checks the expected revision on each row,
and verifies that each usage interval starts and ends on the expected side
of the recorded transition. The rollback activates a new revision with the
original configuration.

The development fixture allows two simultaneous replicas, so its original
connection drains before rollback. A second fixture uses the prepared-fleet
scaler with three TLS Echo peers. The same original WebSocket exchanges data
before promotion, after promotion, and after rollback. The promoted
connection also survives rollback. A fresh connection reaches the restored
revision. The three sessions settle on their original replica and revision,
and the scaler releases both stale allocations after their sessions close.
The fixture runs the real PostgreSQL directory, scaler, gateway and WebSocket
transport with simulated provider allocation and worker enrollment.

## Hosted database evidence

The database fault records the request and availability timestamps. The
reporter can also join an independent RDS receipt with `--rds-failover-receipt`.
It requires before and after `DescribeDBInstances` observations for the same
PostgreSQL Multi-AZ DB instance in the frozen account and region. The after
snapshot must show the prior standby zone as the new primary zone. The
`DescribeEvents` data must include a failover-completion event from the same
instance inside the observed window. RDS documents the completion event as
authoritative and notes that the instance zone update may lag. [RDS Multi-AZ failover](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/Concepts.MultiAZ.Failover.html)
and [RDS event response fields](https://docs.aws.amazon.com/AmazonRDS/latest/APIReference/API_Event.html).

The receipt contains `before` and `after` instance snapshots with a UTC
`observed_at` field and an `events` array from the RDS instance event listing.
The offline checks refuse stale events, restarts without a primary change and
mismatched resource identities. Live RDS collection and hosted qualification
remain pending.

## Verification

Run `ZSJyTS` passed and matched 811 source identities. At 5,000 waiters the
latest 17-second observation recorded 68 renewals, **12.0 ms renewal p99**,
zero renewal failures or fencing, 4,704 overload refusals and 296 timed
capacity refusals. Throughput was 4,273 database transactions/s versus 4,195
at 500 waiters. An earlier run observed 338 ms renewal p99 at the highest
tier, also within the 3,333 ms local lease budget.

The two WebSocket fixtures, four admission checks and 219 gateway, client
and loadtest checks passed with race detection. Four optional Go fixture
cases were skipped. The broader Python staging and harness suite passed
490 checks with one optional compiled-CLI flag case skipped. A Node
rehearsal confirmed the browser client retained the overload code and retry
hint. PostgreSQL stopped and the registered verification job settled.

The retained campaign report is `/private/tmp/p28-load-cont/campaign-report.json`.
Its SHA-256 is `3c72c5f8e9c45f9cb475f3adb9d6da77f1f62ef4be66dd67073b4e9253a88f71`.

## Reproduction

```sh
infra/validation/.venv/bin/python infra/localstack/plan28_campaign.py \
  --run-load /tmp/p28-load-rehearsal
infra/validation/.venv/bin/python infra/localstack/plan28_campaign.py \
  --staging-plan /tmp/suite/plan.json --staging-result /tmp/suite/result.json \
  --rds-failover-receipt /tmp/suite/rds-failover.json
```

The load run needs a fresh private results directory, local PostgreSQL and
localhost access. The wrapper registers the local job before starting the
database and settles it after cleanup.
