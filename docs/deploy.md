# Deploying Semafore: stage and prod

Semafore runs in two permanent AWS environments (eu-north-1) with GPU workers on Nebius.

| | stage | prod |
|---|---|---|
| API / CLI | `https://api.stage.semafore.app` | `https://api.semafore.app` |
| Console | `https://console.stage.semafore.app` | `https://console.semafore.app` |
| Hosts | API, controller, 1 gateway, ClickHouse, TURN relay (t3.large) | API, controller, 2 gateways, ClickHouse, TURN relay (m5.xlarge) |
| Database | RDS PostgreSQL 17, single-AZ, 3-day backups | RDS PostgreSQL 17, Multi-AZ, 14-day backups |
| GPU workers | Nebius H100, at most 1 | Nebius H100, at most 2 |
| Released | every green build of `main` | manually, with approval |

Both environments have deletion protection on the database and keep a final snapshot.

## Day to day: releasing

Releases run in AWS CodePipeline `semafore-release` (eu-north-1, `infra/terraform/pipeline`):

    GitHub main  ->  Stage (CodeBuild: build + release to stage)  ->  Approve  ->  Prod (same commit)

Every push to `main` starts the pipeline. After stage is updated it waits on a manual approval
in the CodePipeline console; approving it releases the same commit to prod. Each release step
is a CodeBuild project (`semafore-release-stage`, `semafore-release-prod`) running
`infra/pipeline/buildspec.yml`, with logs in CloudWatch `/semafore/release/<env>`. Each
environment's build role can reach only that environment's bucket, parameters and hosts.

A release is one Linux binary (API, console, gateway, controller and worker agent) plus the
database migrations. The rollout:

1. publishes the worker agent at `https://get.semafore.app/agent/<sha256>/sema-linux-amd64`;
2. uploads the binary and migrations to the environment's bucket;
3. points the GPU fleet at the new agent (new workers download and verify it at boot);
4. renews the 30-day gateway certificate from the environment's ingress CA;
5. restarts the hosts one at a time (relay, analytics, API — which migrates — controller,
   gateways), waiting for every load balancer target and the API to be healthy before the next.

Secrets are never regenerated. Workers already serving sessions keep their agent until they are
replaced. Release from a laptop with the same tool:

```bash
python3 infra/deploy/semafore_deploy.py build
python3 infra/deploy/semafore_deploy.py release --env stage
python3 infra/deploy/semafore_deploy.py status --env stage
```

Releases must go out at least every 30 days so the gateway certificate is renewed.

## GPU worker image

Workers boot from a Nebius image that only provides the NVIDIA driver, Docker and the NVIDIA
container toolkit (currently `computeimage-e00q00k3ynmtj8rs8k`, driver 575.57.08). The
Semafore agent is not baked in: each worker downloads the release's agent and checks its
SHA-256 before running it. Rebuild the image only to change the driver stack.

Image variants are listed in `infra/worker-image-nebius/images.json`. Switch a placement between
them with `fleet-image`, which moves the image ID, the profile digest and the catalog's `cuda`
fact together (ADR-146). It is a dry run without `--apply`:

```bash
python3 infra/deploy/semafore_deploy.py fleet-image --env stage --placement nebius-h100 --image h100-r595
```

`h100-r595` (driver 595.112.13, CUDA 13.2) is not baked yet; ADR-146 has the approval steps.

## One-time setup (already done once per account/environment)

```bash
export AWS_PROFILE=w0-run
# Terraform state bucket.
terraform -chdir=infra/terraform/state init && terraform -chdir=infra/terraform/state apply
# The release pipeline; then authorize the "semafore-github" connection once in the AWS console
# (Developer Tools > Settings > Connections).
terraform -chdir=infra/terraform/pipeline init && terraform -chdir=infra/terraform/pipeline apply
# Each environment's infrastructure (rerun after changing infra/terraform).
python3 infra/deploy/semafore_deploy.py infra --env stage
# First boot: creates the environment's secrets, ingress CA, Nebius worker group and access key.
python3 infra/deploy/semafore_deploy.py build
SEMA_AUTH0_CLIENT_SECRET=... python3 infra/deploy/semafore_deploy.py boot --env stage
```

`boot` refuses to run twice. In Auth0, allow the stage console's callback and logout URLs.

## Shutting an environment down

Delete the environment's apps first (`sema-app app delete`), so no GPU workers remain. Then:

```bash
infra/validation/.venv/bin/python infra/deploy/semafore_deploy.py down --env stage
```

`down` turns off database deletion protection, destroys the Terraform root (the database leaves a
`<env>-db-final` snapshot), deletes the Nebius worker group and access key that `boot` created and
the `/semaphore/<env>/` SSM parameters. It keeps the artifact bucket and the organization-secrets
KMS key. Rebuild with `infra --env <env>` and `boot --env <env>`; the new database starts empty
unless you restore the final snapshot first. Running `down` again on a destroyed environment only
finishes the Nebius and SSM cleanup.

## Limits to know

- The Nebius controller access key created at boot expires after 365 days.
- Infrastructure changes are applied by an operator (`infra`), not by the pipeline.
- Hosts rerun their bootstrap at every reboot (`sema-bootstrap.service`), reading their secrets
  from SSM and Secrets Manager again.

## Artifact quota activation (migration 0098)

The [quota enforcement contract and local evidence](verification/artifact-quota-enforcement-20261216.md)
adds a mandatory durable allowance to hosted uploads, imports and placement copies.
Existing organizations remain write-fenced until an operator reconciles all retained
versions in every historical store. Stop/revoke and drain pre-quota writers/grants
before activation; preserve zero-byte retired-key tombstones and review the scoped
version-deletion IAM delta. Do not infer readiness from a limit change or URL expiry.

Use `sema-app artifact-storage status|limit|reconcile --org ID` with the normal
process-only database/store configuration. Reconciliation requires the complete
placement catalog and `--confirm-writers-fenced`; this flag records the operator's
reviewed prerequisites, not automatic proof of writer drain. See the contract for
exact commands, limits, safe retry behavior and pending live acceptance.

### Audit maintenance and list contracts (December16)

Migration0099 adds durable managed-weight preparation outcomes;0100 binds each
worker replacement to one newly admitted allocation. R06 organization-qualified
app identity remains a separate migration. Apply the ordered migrations before
running the corresponding API/controller release; do not run mixed writers across
this transition without reviewed rollout coordination.

Managed weights use at most three attempts, a twenty-minute attempt lease (the existing preparation credential lifetime), and
30/60-second retry delays. `preparation_reason`, `preparation_attempts` and
`preparation_retry_at` expose safe categories in operation status; the CLI prints
failure progress and terminal reasons. Corrupt manifests/bytes and insufficient
space stop immediately; transient grants/download/completion failures retry within
the bound. An interrupted attempt retains its credential's expiry fence; repeated
interruption ends visibly. Each attempt owns separate scratch and removes it on
exit; hourly bounded cleanup handles expired abandoned scratch after two hours.
No raw object URL, path, token or upstream error is persisted in these fields.

Object retention runs whenever the artifact bucket is configured, including when
public imports are disabled. Import-history pruning is conditional on that feature.
Each hourly storage pass scans at most64 keys and resumes its cursor; an empty
cursor completes that inventory traversal. Structured `artifact retention page`
logs report scanned keys, cleaned bundles, deleted versions and `backlog_pending`.
`artifact storage retained accounting` logs `retained_accounted_bytes` across the
durable quota accounts, including reserved/uncertain writes. These are page and
ledger metrics, not a claim of complete bucket inventory or a total backlog count.

Retention only removes redundant chunks/attempt versions for completed, verified
blob-layout bundles older than24 hours. Shared blobs, unfinished uploads, unknown
ages and legacy layouts remain retained and quota charged. Reclamation of those
classes needs a separately reviewed reference/expiry policy; never refund unknown
physical versions or weaken the inventory/deletion fences to reclaim space.

Organizations and members support `?page=1&cursor=OPAQUE`; responses contain
`organizations` or `members` and optional `next_cursor`. Continuations reauthorize.
Legacy array requests fail explicitly if the first100 rows would truncate the
list. CLI and console collect complete bounded results and fail the whole read on
later errors. CLI JSON usage follows the existing usage cursor, aggregating totals
after full iteration; CSV keeps its existing export contract. CLI bounds are
64MiB/10,000 pages, with no partial stdout on failure.
