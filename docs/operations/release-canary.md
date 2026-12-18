# Release canary

A synthetic customer that deploys reference apps through the public `sema-app` CLI, waits for
them, sends real requests through the gateway, measures each start-up phase, and deletes
everything. It gates every release and can run nightly. Design: [ADR-145](../adr/0145-release-canary.md).

Status (2026-12-17): built and tested with fakes only, revised after a safety review. It has
never run against stage or prod. It is **disabled** in `infra/canary/canary.json` until the
one-time setup below is done.

**Teardown is `suspend` today.** Organization service keys cannot delete apps, and deleting an app
revokes its session keys, so the canary suspends its apps after each run (the API confirms no
session or machine is left) and resumes and redeploys them next run. See ADR-145, "Open API
decision", for what `teardown: "delete"` needs.

## What it does

| App | What it is | Deployed by | Typical cost per run |
|---|---|---|---|
| `cpu` (`canary-cpu`) | `sema-app init` echo starter, WebSocket, CPU worker, Docker build | the release's CLI, then the published CLI | under $0.01 of t3.small |
| `gpu-8b` (`canary-llm-8b`) | vLLM starter on 1 H100, Qwen3-8B at a pinned commit (12 files, 16.4 GB) imported from Hugging Face | the release's CLI; the published CLI reads its status and sends it a request | about $1.50-2.25 at $4.50/h (15-25 min start + test + teardown) |
| `gpu-multi` | 2-GPU app | disabled until hosted multi-GPU ships | - |

Each step: `sema-app init` → edit `app.json` → `sema-app app resume` if the app is suspended →
`sema-app deploy` (while it runs, the canary polls `sema-app app status --output json` every 5 s)
→ `sema-app connect` with a session grant → cross-version read. After the app's last step:
`sema-app app suspend`, then status until `traffic_phase` is `suspended` (or, in `delete` mode,
`sema-app app delete --wait` until the API confirms `deleted`). The CPU app's second step is the
published CLI updating the app the release's CLI deployed.

Measured per step: time to first ready (`deploy`'s own report), seconds in each phase
(`preparation`, `machine_boot`, `weight_download`, `image_pull`, `app_start`, `gateway_probe`),
and first-request grant, first-output and total latency.

## Safety guarantees

- **Only the canary org.** The canary uses organization service keys (`svc_…`), which the API
  binds to one org. It refuses any other credential, appends `--org <canary_org>` to every call
  and refuses a caller-supplied `--org`, refuses app names outside `canary-*`, allows only `init`,
  `validate`, `deploy`, `connect`, `app status|list|delete|suspend` and `version`, and runs the
  CLI with a private empty home and config directory and a scrubbed environment (no `SEMA_*`
  variable or signed-in session from the machine reaches it).
- **Always gives machines back.** Every app is released in a `finally` (also on SIGTERM/SIGINT;
  a second signal is ignored so teardown can finish, and every CLI process group still running
  is killed first so a deploy cannot resume the app afterwards), with 3 attempts, and the API
  must confirm it holds nothing. An audit then lists the canary org; any `canary-*` app that can
  still hold a machine is a leak. Unconfirmed teardown exits 3 (`leak`) and alarms. Each run
  first sweeps leftovers; an hourly sweeper does the same when no run holds the lock.
- **Bounded spend.** Worst case (GPUs × price × every deadline, including request, cross-reads,
  fault recovery and every teardown attempt) must be under `max_run_usd` ($8); GPU apps need
  `--allow-gpu` (release: `--canary-gpu`) and count against `max_gpu_runs_per_day` (4, counted
  from a marker written before each GPU deploy); every canary app runs at most one replica; one
  run per environment at a time (S3 lock; the holder writes its own expiry, takeover is
  conditional on the ETag).
- **Fault cases** only touch workers found through the canary app's own status and matched by
  allocation label and the environment's cluster prefix (exactly one match, or nothing). The API
  restart case is refused on prod.

## One-time setup (per environment)

1. A human creates the canary organization (console or `sema-app org create canary`) and is its
   owner. Put its `org_…` ID in `environments.<env>.canary_org`.
2. Set `api_origin` (e.g. `https://api.semafore.app`) and `results_bucket` (the environment's
   artifact bucket, `semafore_deploy.py status --env <env>`), so scheduled runs need no Terraform.
3. Issue the keys (deploy key plus one `sessions:mint` key per app, 30 days) into SSM, signed in
   as that owner. It refuses unless the org's name contains "canary", and talks only to
   `api_origin`:

   ```bash
   python3 infra/canary/canary.py rotate-keys --env stage
   ```

   They land at `/semaphore/<env>/canary/deploy-key` and `/semaphore/<env>/canary/session-key/<app>`.
   A session key can be issued only while its app exists, so the first time only the deploy key is
   stored. Then create the apps once (deploys them, sends no request, suspends them; exits 2):

   ```bash
   python3 infra/canary/canary.py run --env stage --bootstrap --apps cpu --candidate-cli <cli>
   ```

   and run `rotate-keys` again. Rotate before the `semafore-canary-keys-<env>` alarm (5 days
   left).
4. Set `"enabled": true` for the environment and commit.
5. Apply the pipeline stack (`infra/terraform/pipeline`): release CodeBuild gets Docker
   (privileged mode), a 240-minute timeout and `cloudwatch:PutMetricData` on `Semafore/Canary`;
   adds the sweeper (on), nightly schedule (off), alarms, SNS topic and the `semafore-canary`
   dashboard. Opt in with `canary_nightly_environments` and `canary_gpu_environments`.

## Running it

```bash
python3 infra/canary/canary.py run --env stage --dry-run --candidate-cli dist/releases/<version>/sema-cli
```

Prints the plan and worst-case cost; touches nothing. Then, after approval:

```bash
python3 infra/canary/canary.py run --env stage --apps cpu --candidate-cli dist/releases/<version>/sema-cli
```

```bash
python3 infra/canary/canary.py run --env stage --apps gpu-8b --allow-gpu --candidate-cli dist/releases/<version>/sema-cli
```

Exit codes: `0` passed; `1` failed (the platform misbehaved: a step or an enforced SLO); `2` no
verdict (refused before acting, or a set-up problem such as a refused key or delete, a bug in the
canary, an interruption); `3` teardown not confirmed. `failures` and `problems` in the record say
which.
The record is printed at the end (`<workdir>/<run_id>.json`) and stored at
`s3://<bucket>/canary/results/<date>/<run_id>.json`.

### In a release

`semafore_deploy.py release` now:

1. records the release it replaces (`state/release.json` → `previous`) and saves this release's
   role scripts under `state/release-scripts/<agent sha256>/`;
2. after each host restart checks **on the host** that the release binary hash is installed and
   its unit is active (API: also answers locally), then soaks (API 120 s, others 30 s) and fails
   if the unit restarted or its main PID changed, or the public API failed a health check;
3. runs the canary with the release's own CLI (`--canary auto|required|off`; GPU apps only with
   `--canary-gpu`);
4. on a failed host gate or a canary **verdict** (exit 1, or 3 with a failed step), rolls every
   touched host back to the previous agent (downloaded from its immutable
   `get.semafore.app/agent/<sha256>/…` URL and checked), restores the fleet catalog pins and the
   previous release's migration files (`state/release-migrations/<sha256>/`), reruns the
   previous release's own role scripts, verifies each host again, records `rolled_back_from`,
   and exits non-zero.

A canary with **no verdict** (exit 2: not configured, no key, budget, lock, a refused credential,
a bug or plumbing error; or exit 3 with no failed step) fails the release without a rollback:
the release stays and is recorded as `canary: not_run`. `--no-rollback` leaves a failed release
in place. Schema changes stay on rollback (migrations are additive). The first rollback after
this change has no saved role scripts or migration files for the previous release; it logs that
and uses this checkout's scripts and the failed release's migration files.

The CodePipeline passes `--canary-gpu` when the release project's `SEMAFORE_CANARY_GPU` is `1`
(`canary_gpu_environments`).

### Report

```bash
python3 infra/canary/canary.py report --env prod --days 7 --html canary.html
```

Markdown on stdout: latest runs, per-app medians (ready, first request, slowest phase), SLO
breaches and leaks. CloudWatch metrics (namespace `Semafore/Canary`, dimensions `Environment`,
`App`, `Cli`, `Phase`): `ReadySeconds`, `PhaseSeconds`, `FirstRequestSeconds`, `StepSucceeded`,
`SloBreaches`, `RunSucceeded`, `TeardownFailed`, `TeardownSeconds`, `CredentialDaysLeft`.

### SLOs

Per app in `canary.json` under `slo`: `ready_s`, `first_request_s`, `phase:<phase>` and
`recovery_s` (fault cases), each with `max` seconds and `enforce` (fails the gate) or report-only.
Shipped: CPU ready < 180 s and 8B ready < 1500 s report-only until a baseline exists (one slow
sample must not roll prod back); first request 10 s (CPU) / 30 s (GPU) enforced. A step that
errored or was interrupted is not also judged by its SLOs. Run a few baselines on stage before enabling the
gate on prod, then tighten.

### Fault cases (on demand)

```bash
python3 infra/canary/canary.py fault --env stage --case worker-kill --apps gpu-8b --allow-gpu --candidate-cli <cli>
```

```bash
python3 infra/canary/canary.py fault --env stage --case lease-expiry --apps gpu-8b --allow-gpu --candidate-cli <cli>
```

```bash
python3 infra/canary/canary.py fault --env stage --case api-restart --apps cpu --candidate-cli <cli>
```

`worker-kill` deletes the worker during weight download, `lease-expiry` stops it, `api-restart`
restarts the API (stage only) during start-up. These need operator AWS and Nebius sign-in. Each
passes when the app is ready again within `recovery_s`, a request succeeds, and no worker is left.

## When it alarms

- `semafore-canary-teardown-<env>`: run `python3 infra/canary/canary.py sweep --env <env>`; if
  apps remain, `sema-app app status --org <canary_org> --name <app>` with the canary deploy key
  shows what holds them; last resort, delete the Nebius instance with label
  `semaphore-allocation=<allocation>`.
- `semafore-canary-failed-<env>`: read the run record (`failures`, `steps[].diagnostics`), then
  `semafore_deploy.py logs --env <env> --id <request id>`.
- `semafore-canary-keys-<env>`: `rotate-keys`.

## Costs to approve before the first real runs

| Command | Paid resources | Expected cost |
|---|---|---|
| `run --env stage --apps cpu` | 2 × t3.small for ~5 min, results in S3, ~10 metrics | < $0.05 |
| `run --env stage --apps cpu --bootstrap` (first time) | as above, no request | < $0.05 |
| `run --env stage --apps gpu-8b --allow-gpu` | 1 × H100 for ~20-30 min; 16.4 GB import into the canary org's storage (kept) | ~$1.50-2.25 (worst case $7.42, cap $8) + ~$0.40/month storage |
| Release with canary, per release | CPU app only by default (< $0.05); with `--canary-gpu` as above, plus ~25 min of `BUILD_GENERAL1_LARGE` | ~$0.30 / ~$2-3 |
| Nightly (per env, when enabled) | as one CPU+GPU run, plus `BUILD_GENERAL1_SMALL` | ~$2/night |
| Hourly sweeper (per env) | ~1-2 min `BUILD_GENERAL1_SMALL` per hour | a few dollars a month |

Prices are list estimates ($4.50/h H100 from `semafore_deploy.py`, $0.0208/h t3.small); check
current AWS and Nebius pricing before approving.

## Not yet verified

- Nothing has run against a real environment: CLI JSON shapes are taken from the code, not from
  live output.
- S3 conditional writes (`--if-none-match`) need a recent AWS CLI in CodeBuild.
- The pinned vLLM image must support Qwen3 (vLLM ≥ 0.8.5).
- Docker in CodeBuild privileged mode for the CPU app's build; `build: inline` avoids it.
- `suspend` mode: how a resumed app with `max_replicas: 1` replaces its old revision with the
  newly deployed one (the 2026-12-16 replace bug sits on this path), and so how much of the
  measured start-up is the replace.
- `sema-app app list --output json` field names (`state`, `traffic_phase`) are read from the Go
  types, not from live output.
- The hosted multi-GPU reference app.

## Tests

```bash
infra/validation/.venv/bin/python -m pytest infra/canary/tests infra/deploy/tests -q
```

## Turning the stage canary on (hardening E17)

`infra/canary/canary.json` has stage's API origin filled in and stays `enabled: false`, because
enabling it without a canary organization fails every stage release (`CanaryNotRun`). To turn
it on:

1. On stage, create the canary organization and its deploy key (steps 1-2 above); put the
   `org_…` ID in `environments.stage.canary_org` and the key in SSM under
   `/semaphore/stage/canary/`.
2. Set `environments.stage.enabled` to `true` and merge. The next stage release runs the CPU app
   (and `gpu-8b` with `--canary-gpu`), plus the `worker-kill`, `lease-expiry` and `api-restart`
   faults. The release gate supplies the results bucket and origin from Terraform outputs.
