# Running R5 (resilience and soak) yourself

R5 is the fifth row of the [run matrix](22-real-environment-run-matrix.md): RS-01..RS-08 and
PL-12 on AWS staging. A paid run that needs fresh explicit approval. Frozen limit 4 hours (the
suite maximum); expected about 3.1 hours: ~26 min infrastructure, AMI and role startup, ~155 min
of workloads (2 h of them the PL-12 soak), ~5 min teardown. Setup, sign-in, pack and freeze are
as for [R4](22-r4-runbook.md). R5 adds harness code and a staging fault (ClickHouse stop and
start on the analytics host), so build a new pack from the commit that carries it.

## Workloads and gates

| Workload | Row | Gates |
|---|---|---|
| `gateway-restart` | RS-02 | one of two gateways killed 8 s mid-load; sessions after the kill served by the other; it runs again |
| `controller-restart` | RS-03 | controller killed 2 s into a burst, restarted 5 s later; every session served; fleet within cap; new epoch; **warm floor restored** (new gate) |
| `postgres-restart` | RS-04 | RDS reboot with Multi-AZ failover mid-load; every process survives; sessions settle once; the app serves again |
| `rs-05-analytics-outage` | RS-05 | ClickHouse stopped 60 s under load; sessions requested during the outage are served; after recovery ClickHouse counts = PostgreSQL |
| `turn-outage` | RS-06 | relay down: browser sessions refused clearly; served after it returns |
| `rs-08-slow-reader` | RS-08 | one stream reader stalls 60 s during a 120-session flood; the live reader sees every event once; the slow one sees none twice and loses none without a `gap` marker; the API keeps running |
| `pl-12-soak` | PL-12 | 2 h of 2 s sessions every second (7200); goroutines, open files, heap level per service (as CM-09); controller backlogs (unsettled, orphaned, cleanup-pending, usage-mismatched) do not grow |
| `worker-kill` | RS-01 | one of two workers terminated mid-load; released; replacement ready; sessions after the fault served. **Known failing since R2** (2/32 after-fault sessions lost); placed last so it cannot cost the row its other evidence |

Every workload also runs the shared invariants: usage = sessions clients saw, nothing open or
held, no provider resource doubly owned. Settled usage is read in slices under the API's
1000-session cap (R4 CM-09 finding), so the soak's 7200 sessions reconcile.

**Not on staging:** RS-07 (lost or ambiguous provider create). A real EC2 create cannot be made
ambiguous on purpose; it runs locally with simulated workers (`ec2-timing`, `never-enroll`,
`--workload more-faults`) and in the Go provider tests. **Limits:** PL-12 measures table and
outbox growth only through the controller's backlog gauges; staging has no database shell.

## Each time

1. Build the pack from the R5 commit:

   ```bash
   infra/validation/.venv/bin/python infra/validation/staging_pack.py \
     --out dist/w0-assets-$(date +%Y%m%d)-r5 --rds-ca dist/w0-assets-20261121/rds-ca.pem
   ```

2. `aws login --profile w0-console` **immediately before freezing**; check
   `python3 tools/agent_harness.py status` shows no active resources and you as owner.
3. Freeze and validate exactly as R4 step 2, with the new pack and `--workload r5`.
4. Run after approval, in a terminal (masked input and browser sign-in), then read
   `$S/run/result.json` (each workload's `checks`; `complete` alone proves nothing) and confirm
   with AWS describe calls that nothing remains:

   ```bash
   AWS_PROFILE=w0-run tools/with-test-identity.sh infra/validation/.venv/bin/python \
     infra/localstack/staging_suite.py --plan "$S/plan.json" --artifacts <new pack> \
     --workload r5 --work "$S/run" --run --owner <writer session ID>
   ```

   The suite registers the run itself; do not register it by hand first.

Rehearse locally with `SEMA_R5_SOAK_S=1800 tools/with-test-identity.sh
infra/validation/.venv/bin/python infra/localstack/stack.py run --workload r5` (30-minute soak,
still above the 1000-session usage cap).
