# Running R4 (concurrency and admission) yourself

R4 is the fourth row of the [run matrix](22-real-environment-run-matrix.md): CM-01..CM-09 on AWS
staging. A paid run (4-hour limit, about 1.5 hours expected, mostly the 30-minute churn) that
needs fresh explicit approval. Setup, sign-in, pack and freeze are as for
[R3](22-r3-runbook.md); R4 adds only harness code, so the R3 pack (`dist/w0-assets-20261121-r3`)
is current unless deployed code changes.

## Workloads and gates (`infra/localstack/concurrency.py`)

| Workload | Row | Gates |
|---|---|---|
| `cm-01-burst` | CM-01 | 2× capacity at once; no replica above its slots, app never above capacity, no session settled twice |
| `cm-02-race` | CM-02 | one slot, two gateways; one session at a time on the slot; both gateways admitted sessions |
| `cm-03-fairness` | CM-03 | six waiters on one slot, 1.5 s apart; all served, oldest first |
| `cm-04-ramp` | CM-04 | Poisson arrivals past capacity; queue p50/p95 and refusal reasons recorded (OBS) |
| `cm-05-orgs` | CM-05 | two organizations, one fleet; each within its cap; B fully served while A floods |
| `cm-06-create` | CM-06 | burst from zero workers; no surplus or duplicate worker |
| `cm-07-lifecycle` | CM-07 | under load: replace (new worker launches before the old stops), then drain the successor (admits no new session) |
| `cm-08-writers` | CM-08 | two live stream readers see the same events once each; ClickHouse counts each settled session once |
| `cm-09-churn` | CM-09 | 30 minutes of 1 s sessions; goroutines (×1.5/+50), open files (×1.5/+20), heap (×2/+32 MiB) level per service |

Every workload also runs the shared invariants: usage = sessions clients saw, nothing open or
held, no provider resource doubly owned. Limits: staging has one controller, so CM-08 covers
two readers, not two shippers (Go tests cover those, ADR-101); CM-02 shows both gateways
admitting for one slot, not a timed race on the same release.

## Each time

1. `aws login --profile w0-console` **immediately before freezing**; check
   `python3 tools/agent_harness.py status` shows no active resources and you as owner.
2. Freeze (read-only) and validate:

   ```bash
   set -a; . ~/.config/semaphore/auth0.env; set +a
   IP=$(curl -s https://checkip.amazonaws.com)
   S=$(mktemp -d dist/r4-session.XXXXXX) && chmod 700 "$S"
   AWS_PROFILE=w0-run infra/validation/.venv/bin/python infra/validation/staging_freeze.py --suite \
     --config dist/w0-config-20261116.json --artifacts dist/w0-assets-20261121-r3 \
     --auth0-subject "$W0_AUTH0_SUBJECT" --operator-cidr "$IP/32" \
     --worker-hourly-cost-micros 23000 --standard-vcpus 8 \
     --service-type t2.small --relay-type t2.small --builder-type t2.small --worker-type t2.small \
     --out "$S/plan.json"
   infra/validation/.venv/bin/python infra/localstack/staging_suite.py \
     --plan "$S/plan.json" --artifacts dist/w0-assets-20261121-r3 --workload r4
   ```

3. Run after approval, then read `$S/run/result.json` (each workload's `checks`; `complete`
   alone proves nothing) and confirm with AWS describe calls that nothing remains:

   ```bash
   AWS_PROFILE=w0-run tools/with-test-identity.sh infra/validation/.venv/bin/python \
     infra/localstack/staging_suite.py --plan "$S/plan.json" --artifacts dist/w0-assets-20261121-r3 \
     --workload r4 --work "$S/run" --run --owner <writer session ID>
   ```

Rehearse locally with `SEMA_R4_CHURN_S=600 tools/with-test-identity.sh
infra/validation/.venv/bin/python infra/localstack/stack.py run --workload r4`.
