# Running R2 (staging suite) yourself

R2 is the second row of the [run matrix](22-real-environment-run-matrix.md): it creates the AWS
staging environment, runs the tenants, team, worker-kill, gateway-restart, controller-restart and
console workloads behind one sign-in, and always tears down. It is a paid run with a 4-hour hard
limit and needs fresh explicit approval. Setup and the AWS sign-in are the same as
[R1](22-r1-runbook.md).

## Topology (resolved offline 2026-11-21)

Window `w1`, t2.small everywhere: 2 gateways, 2 CPU workers, service, relay and builder:
**7 of the 8** Standard vCPUs the account's quota allows. RDS PostgreSQL 17 (db.t4g.medium,
Multi-AZ) and a NAT gateway as in R1.

## Each time

1. Sign in (`aws login --profile w0-console`) and check `python3 tools/agent_harness.py status`:
   `active_resources` is `[]` and the `owner` is your writer session.

2. **Freeze a suite packet** for your current network (read-only AWS calls; single-use run ID):

   ```bash
   set -a; . ~/.config/semaphore/auth0.env; set +a
   IP=$(curl -s https://checkip.amazonaws.com)
   S=$(mktemp -d dist/r2-session.XXXXXX) && chmod 700 "$S"
   AWS_PROFILE=w0-run infra/validation/.venv/bin/python infra/validation/staging_freeze.py --suite \
     --config dist/w0-config-20261116.json --artifacts dist/w0-assets-20261121b \
     --auth0-subject "$W0_AUTH0_SUBJECT" --operator-cidr "$IP/32" \
     --worker-hourly-cost-micros 23000 --standard-vcpus 8 \
     --service-type t2.small --relay-type t2.small --builder-type t2.small --worker-type t2.small \
     --out "$S/plan.json"
   ```

   The suite pins `infra/localstack` too, so freeze after any change there. Rebuild the pack
   (see R1) only if deployed code changed since `dist/w0-assets-20261121b`.

3. **Validate offline** (no AWS calls):

   ```bash
   W=tenants,team,worker-kill,gateway-restart,controller-restart,console
   infra/validation/.venv/bin/python infra/localstack/staging_suite.py \
     --plan "$S/plan.json" --artifacts dist/w0-assets-20261121b --workload "$W"
   ```

4. **Run it** in a Terminal, after approval:

   ```bash
   AWS_PROFILE=w0-run tools/with-test-identity.sh infra/validation/.venv/bin/python \
     infra/localstack/staging_suite.py --plan "$S/plan.json" --artifacts dist/w0-assets-20261121b \
     --workload "$W" --work "$S/run" --run --owner <writer session ID>
   ```

   `with-test-identity.sh` supplies the Auth0 secret (Keychain) and `SEMA_LOCAL_SECOND_EMAIL`
   (the team journey's second user), so nothing is asked at launch.

5. **Stay at the Mac.** Sign in as the test user when the first Chrome window opens, and as the
   **second** test user in the second window the team journey opens; approve each code within
   5 minutes 20 seconds.

6. **Read** `$S/run/result.json`: `status`, `workloads`, `teardown.verified_empty`.

## If it stops

- Every failure tears down. If teardown is not verified, the run stays registered; finish it with
  the `--attach --teardown-only` command the runner prints. Never resolve it by hand while
  anything billable remains.
- A run that was interrupted but is still up can resume the unfinished workloads with `--attach`
  (same plan, artifacts and work directory).
