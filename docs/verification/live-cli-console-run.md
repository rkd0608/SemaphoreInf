# Hosted platform end-to-end run

The release needs both the hosted backend suite and a developer journey through the CLI and
web console. Use a CPU echo app for the developer journey. The API serves the existing console on
the same HTTPS origin, including the app's Test tab. The Linux release binary already
has the console embedded. This run exercises the developer's app from the same identity
and app URL in both clients.

## Operator preparation

- Use the verified CPU pack under `dist/cli-console-logged-20261202`. Confirm the exact
  Auth0 pilot subject, staging API and TURN names, AWS account and region, and public
  operator IPv4 address before freezing. The historical local staging config is a
  starting point for this readback.
- Use `infra/validation/staging_freeze.py --suite` to pin the existing assets and read the
  account, EC2 quota, instance offerings, RDS engine and AMI. Use
  `infra/localstack/staging_suite.py --plan PLAN --artifacts ASSETS --workload staging`
  to validate the frozen selection offline.
- Enable `central_service_logs` in the staging config and record the exact log groups with
  the freeze. During the live smoke, follow a CLI or console request ID into
  CloudWatch and check the API, controller, and gateway streams have arrived.
  [Delivery and audit guide](../../infra/terraform/delivery/README.md)
- Review the exact frozen diff and obtain explicit approval for the retained CPU window.
  Use the local visible operator terminal, a fresh work directory, and `--workload staging
  --keep` for that approved run. A temporary AWS session and the masked Auth0 client
  secret are needed in the operator terminal. The team workload uses a second test identity.

The read-only AWS identity check returned an expired-credentials error on 2026-12-02 ET.
The live freeze is pending credential renewal.

## Backend evidence

The native staging suite covers provisioning, cold start, steady and burst admission,
churn, long sessions, HTTP streaming, WebSocket and WebRTC, rollout and rollback, tenant
isolation, the team and scoped Console contracts, worker and service restart or loss,
PostgreSQL failover and TURN outage. Save the per-workload verdicts, raw observations,
usage joins and release receipts. The run is incomplete while any required case lacks its
evidence or has a failed or skipped verdict.

The [Plan 28 candidate](plan28-native-candidate-20261202.md) also binds prepared delivery,
load and RDS transition evidence, GPU comparisons, recycle, capacity and soak. Use its
bounded CPU and H100 windows for the remaining backend assertions on the same release.
The standard CPU suite supplies one portion of the backend evidence. Review the window
budgets against the selected workload list before freezing and keep unsupported or
unverified checks visible in the final report.

## Developer run

In a second terminal, point the candidate CLI at the approved origin. Use a staging
profile and a fresh directory. The developer needs a Docker daemon to build and push
the sample app.

```sh
export SEMA_API_URL='https://<approved-staging-host>'
export SEMA_CLI_PROFILE='cli-console-stage'
sema='/Users/rakshitdwivedi/SemaphoreInf/dist/cli-console-logged-20261202/sema-cli'

"$sema" auth login --origin "$SEMA_API_URL"
"$sema" org create --name "CLI Console Staging"
"$sema" init cli-console-echo
cd cli-console-echo
"$sema" deploy
"$sema" app status
"$sema" connect --message 'hello from the CLI'
"$sema" console
```

Verify that Chrome shows the same organization and app as the CLI. Open **Test**, enter
`hello from the console`, and click **Send**. Check the echoed reply and the timing.
Check the app's Logs and session or usage views. Retain the deployment, CLI reply,
browser reply, and the two distinct sessions on the same serving revision as evidence.
The operator can finish the seeded console check with `done`. The staging stack stays
available for the developer journey and subsequent inspection.

After the developer check, suspend the developer's app and confirm its workload releases
before the fault phase. This frees the selected worker slots and preserves the retained
staging stack.
