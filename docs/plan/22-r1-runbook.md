# Running R1 (W0 smoke) yourself

R1 is the first row of the [run matrix](22-real-environment-run-matrix.md): it creates a small
AWS staging environment, signs in, runs one session, settles usage and tears everything down. It
costs money while it runs (about 6 t2.small hosts, a small RDS, a NAT gateway) and has a 3-hour
hard limit. Run it from this Mac, in the repository root.

## One-time setup (already done on this Mac)

- AWS CLI profile `w0-console` (browser sign-in) and `w0-run`, which fetches fresh credentials
  from it on demand so a long run never expires (`~/.aws/config`).
- Auth0 client secret in the macOS Keychain item `semaphore-auth0-client-secret`.
- Test user IDs and the second user's email in `~/.config/semaphore/auth0.env` (mode 600).
- `tools/with-test-identity.sh` loads both into a run without showing them.

## Each time

1. **Sign in to AWS** if the last sign-in is more than a few hours old:

   ```bash
   aws login --profile w0-console
   ```

   Check it: `aws sts get-caller-identity --profile w0-run` must print the account.

2. **Check nothing is still running from an earlier run.** The runner refuses to start while
   the harness lists an active resource:

   ```bash
   python3 tools/agent_harness.py status
   ```

   `active_resources` must be `[]`, and the `owner` must be your writer session.

3. **Freeze a packet** for your current network (each packet's run ID is single-use; a new
   Wi-Fi network means a new public IP, so freeze again after changing networks):

   ```bash
   IP=$(curl -s https://checkip.amazonaws.com)
   S=$(mktemp -d dist/w0-session.XXXXXX) && chmod 700 "$S"
   AWS_PROFILE=w0-run infra/validation/.venv/bin/python infra/validation/staging_freeze.py \
     --config dist/w0-config-20261116.json --artifacts dist/w0-assets-20261121b \
     --auth0-subject 'auth0|6afb4996349c598be00d14da' --operator-cidr "$IP/32" \
     --worker-hourly-cost-micros 23000 --standard-vcpus 8 \
     --service-type t2.small --relay-type t2.small --builder-type t2.small --worker-type t2.small \
     --out "$S/plan.json"
   ```

   If the code changed since `dist/w0-assets-20261121b` was built, rebuild the pack first:
   `infra/validation/.venv/bin/python infra/validation/staging_pack.py --out <new dir> --rds-ca
   dist/w0-assets-20261121/rds-ca.pem`, and pass the new directory as `--artifacts`.

4. **Run it** in a Terminal (it needs a real terminal and opens Chrome):

   ```bash
   AWS_PROFILE=w0-run tools/with-test-identity.sh infra/validation/.venv/bin/python \
     infra/validation/staging_w0.py --plan "$S/plan.json" --artifacts dist/w0-assets-20261121b \
     --work "$S/run" --owner <writer session ID> --run
   ```

5. **Stay at the Mac for the sign-in.** After about 30 minutes (infrastructure, worker image,
   role startup) it prints `W0 sign-in ready` and opens Chrome. Sign in as the test user and
   confirm the code within **5 minutes 20 seconds**, or the run fails and tears down.

6. **Read the result** in `$S/run/result.json`: `status`, the `stages`, and `teardown`.
   `teardown.verified_empty` must be `true`; the runner then resolves its own registry entry.

## If it fails

- Every failure tears down automatically; let it finish (deleting the database takes minutes).
- `curl 35` at organization: the network is filtering the staging domain (it happened on
  2026-11-17 and 2026-11-21). Change networks, then freeze again.
- The runner now waits up to 10 minutes for AWS to remove the deleted database's automatic
  snapshot before deciding. If `verified_empty` is still `false`, something really remains:
  check it with the AWS describe calls and clean it up before resolving the registry entry;
  never resolve it while anything billable remains.
