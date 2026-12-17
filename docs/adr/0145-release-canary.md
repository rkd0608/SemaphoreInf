# ADR-145 Release canary: a synthetic customer gates every release

Status: proposed 2026-12-16. Built and tested with fakes only; never run against stage or prod.

## Context

On 2026-12-16 a customer-style vLLM deploy on prod took more than two hours and hit six bugs no
test caught: the worker lease expired during a large weight check, the CUDA image did not match
the worker driver, replace failed at `max_replicas: 1`, CLI status reads broke across releases, a
release took the API down for seven minutes and still reported success, and start-up progress
never reached prod. Each one is on the path a customer walks: the public CLI, real-size weights,
a real H100 and the public gateway. Nothing exercised that path before customers did.

The release tool (`infra/deploy/semafore_deploy.py release`, run by the CodePipeline
`semafore-release` for stage, then after approval for prod) restarts hosts one at a time and
waits for load-balancer health plus one 200 from `/v1/auth/providers`. A crash-looping API
(`Restart=on-failure`) can pass both between crashes.

## Decision

1. **The canary is a customer, not an operator.** It drives only the public `sema-app` CLI
   (`init`, `deploy`, `app status`, `connect`, `app delete`) with an organization service key
   (`svc_…`) of a dedicated canary organization. A service key is bound to one organization by
   the API (`orgTx` returns not-found for any other org), so the credential cannot reach a
   customer organization. The canary also refuses any other credential shape, pins `--org` to
   the configured canary org on every call, refuses app names outside `canary-*`, and runs the
   CLI with a private, empty config directory and a scrubbed environment so an operator's own
   signed-in session is never used.

2. **Reference apps.** (a) `cpu`: the `sema-app init` echo starter (WebSocket, CPU worker);
   (b) `gpu-8b`: the vLLM starter on one H100 serving Qwen3-8B, whose 16.4 GB of weights are
   imported from Hugging Face at a pinned commit through `artifact-source.json`, so the API
   prepares the real-size weights and the worker downloads them (ADR-122, ADR-141); (c) a
   multi-GPU app is a config entry left disabled until Plan 38's hosted multi-GPU path ships.

3. **Two CLI versions.** Each app is deployed by the CLI built from the release being tested
   and, for the cheap CPU app, again by the CLI customers have today (`get.semafore.app/latest`,
   checked against its `SHA256SUMS`). While the GPU app is live, the published CLI also reads
   its status and sends it a request, which covers cross-version reads without paying for a
   second GPU start.

4. **Measured phases.** While `sema-app deploy` runs, the canary polls `app status --output
   json` every 5 s and classifies each answer into one phase: `preparation`, `machine_boot`,
   `weight_download`, `image_pull`, `app_start`, `gateway_probe`, `ready`. Phase seconds are the
   time spent in each, so order and skipped phases do not matter. `deploy`'s own report gives
   time to ready; `connect --output json` gives grant, first-output and total latency.

5. **Always tear down, bounded spend.**
   - Every app the run creates is deleted in a `finally` block (and on SIGTERM/SIGINT), with
     retries, then confirmed absent from `app list`. A run that cannot confirm deletion exits 3
     (`LEAK`), emits `TeardownFailed`, and alarms.
   - Before a run, leftover `canary-*` apps in the canary org are deleted (sweep).
   - A run computes its worst-case cost (GPUs × hourly price × the sum of its deadlines) and
     refuses to start above `max_run_usd`. GPU apps also need `--allow-gpu`, count against
     `max_gpu_runs_per_day` (read from stored results), and must declare `max_replicas` and
     `min_warm` of at most 1.
   - One run per environment at a time: an S3 lock written with `If-None-Match: *`, taken over
     only after it is older than the longest possible run.

6. **Release gate and rollback.** `release` now (a) records the release it replaces, (b) after
   each host restart checks on the host that the new binary hash is installed and the service is
   active, then requires the API to stay healthy for a soak window with no service restarts
   (`NRestarts` unchanged, same main PID), and (c) runs the canary against the released
   environment. A failed host check or a failed canary rolls every updated host back to the
   previous release's agent, which is content-addressed and immutable at
   `get.semafore.app/agent/<sha256>/…`, and the release exits non-zero. Rollback is binary only:
   migrations are additive and the old binary applies only its own embedded list. A canary that
   cannot start (missing key, budget, lock) fails the release without rolling back;
   `--canary off` skips it explicitly and is recorded in `state/release.json`.

7. **Results.** Each run writes one JSON record (local file and
   `s3://<env artifact bucket>/canary/results/<date>/<run>.json`) and CloudWatch metrics in
   namespace `Semafore/Canary` (dimensions `Environment`, `App`, `Cli`, and `Phase` for phase
   seconds). SLOs are configured per app, each `enforce`d (fails the gate) or report-only. A
   `report` command renders a Markdown or HTML summary from stored records.

8. **Nightly.** A CodeBuild project and EventBridge schedule per environment run the same
   command at 03:00 UTC. The schedule is created disabled; turning it on is a deliberate,
   priced decision.

9. **Fault cases** run on demand only, against canary-owned workers found through the canary
   org's own app status: delete the worker during weight download, stop it until its lease
   expires, and restart the API during start-up. The API restart touches every customer, so it
   is refused on prod. Each case passes when the app is ready again within its recovery SLO, a
   request succeeds, and teardown leaves nothing behind.

## Consequences

- Every gated release pays for one H100 start of an 8B model (about 15-25 min, roughly $1.50-
  $2.00 at $4.50/h) plus a few CPU-worker minutes; the cap and the daily limit bound mistakes.
- The canary org needs two kinds of key, created by a human owner because service keys cannot
  mint keys: one deploy key (`apps:read,deploy:write,logs:read`) and one `sessions:mint` key per
  canary app. Keys live at most 30 days; `rotate-keys` re-issues them into SSM and the canary
  emits `CredentialDaysLeft` so expiry alarms before it fails a release.
- Releases take longer: soak plus canary add about 20-30 minutes on prod.
- Docker must be available where the CPU app is built (CodeBuild privileged mode), or the CPU
  app is configured with `build: inline`, which deploys a pinned public image with no build.
- Not yet proven: nothing here has run against a real environment.
