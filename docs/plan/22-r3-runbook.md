# Running R3 (MVP data) yourself

R3 is the third row of the [run matrix](22-real-environment-run-matrix.md): cold start, cost,
budget alerts, app output and console reads on the AWS staging environment. It is a paid run with
a 4-hour hard limit and needs fresh explicit approval. Setup, sign-in and the freeze are the same
as [R2](22-r2-runbook.md); only the pack and the workload row differ.

## What it checks

| Workload | Matrix | Gate |
|---|---|---|
| `cold-start` | A2/DC-03 | one session waits for a worker to launch, enroll and start (recorded) |
| `cost` | DC-06, DC-01 | serving + idle = billed for the totals and every app/revision group; a known price; cost session-minutes = settled usage minutes (±2 %, at least 0.05 min) |
| `budget-alert` | A5 | a `deploy:write` key sets a budget that fills in about four minutes; the alert level and then 100 % each arrive once, in order, on the live event stream; the budget records 100 % |
| `app-output` | DC-04 | the app prints a numbered line every second (a command prefix on the echo fixture; same image); `sema-app app logs --follow` receives them with no duplicate, no gap, p95 print-to-follower delay under 2 s |
| `console-reads` | DC-05, DC-02 | summary, sessions, workers, activity, usage, cold start, costs and series answer 200 to the organization's own key, 404 to another organization's key, 401 without one; the sessions list equals settled usage; ClickHouse's `session.ended` count equals PostgreSQL's settled sessions within 3 minutes |

The print-to-follower delay compares the worker's clock with the Mac's; both use NTP, so it is
within tens of milliseconds, but a large skew would show as delay.

## ClickHouse on staging (ADR-101)

Staging runs ClickHouse 24.8 (the version the local stack runs) on its own t2.small analytics
host. The image is the pinned linux/amd64 manifest
`clickhouse/clickhouse-server@sha256:0aed39f1983c18b4d20c9f2a19dff772e97bab13bc00b8639570950f2c4bfef3`,
saved into the pack as `clickhouse.tar`, so nothing is pulled from a registry during the run.
`infra/staging/analytics-bootstrap.sh` loads it with a low-memory configuration, a `sema` user
stored only as the password's SHA-256, and a `default` user limited to the host itself. Only the
API and controller security groups reach port 8123; the analytics host cannot read the database
secret. The API and controller receive the password and `--clickhouse-url` and create the schema
when they start. The extra host makes the suite topology **8 of the 8** Standard vCPUs (W0: 7).

## Each time

1. **Rebuild the pack** (the ClickHouse image is new in it), from the repository root:

   ```bash
   infra/validation/.venv/bin/python infra/validation/staging_pack.py \
     --out dist/w0-assets-$(date +%Y%m%d)-r3 --rds-ca dist/w0-assets-20261121/rds-ca.pem
   ```

2. **Sign in, check the harness and freeze** exactly as R2 steps 1–2, passing the new pack as
   `--artifacts`.
   **Sign in again right before freezing** (`aws login --profile w0-console`), even if an earlier
   sign-in still works: the session's lifetime is fixed from sign-in, and attempt 1 failed when a
   morning session expired minutes into the apply. The runner's hint names `w0-run`, but that
   profile only borrows the `w0-console` session.

3. **Validate offline**:

   ```bash
   infra/validation/.venv/bin/python infra/localstack/staging_suite.py \
     --plan "$S/plan.json" --artifacts <new pack> --workload r3
   ```

4. **Run** after approval (`--workload r3`; the team journey is not in R3, so only one sign-in):

   ```bash
   AWS_PROFILE=w0-run tools/with-test-identity.sh infra/validation/.venv/bin/python \
     infra/localstack/staging_suite.py --plan "$S/plan.json" --artifacts <new pack> \
     --workload r3 --work "$S/run" --run --owner <writer session ID>
   ```

5. **Read** `$S/run/result.json`: each workload's `checks` (a workload marked `complete` can
   still contain failed checks), and `teardown.verified_empty`.

## Rehearse locally first

`stack.py run --workload r3` runs the same five workloads against the local stack (its own
ClickHouse and, since R3, a nominal worker price so cost and budgets are exercised):

```bash
tools/with-test-identity.sh infra/validation/.venv/bin/python infra/localstack/stack.py run --workload r3
```
