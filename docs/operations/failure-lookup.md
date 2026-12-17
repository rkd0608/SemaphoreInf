# Finding a failure from what a customer pastes

Written 2026-12-16. Applies to the permanent `stage` and `prod` environments.

## What the customer sees

- **Any API error** from `sema-app` prints the API's error code, a docs link and the request ID:

  ```
  ✗ organization API returned HTTP 503: service temporarily unavailable
    code unavailable
    docs https://docs.semafore.app/errors#unavailable
    request req_J4OXBFL4ECDJN4E65W7EOLG4W7
  ```

  On a plain stream (CI, pipes) the request ID is a second line: `sema-app: request req_...`.
  The console shows the same code (linked to the docs) and request ID on a failed load.
  The organization API sets `X-Request-ID` on every `/v1/orgs/...` response. Other routes, such as
  the legacy `/v1/apps` tenant API, do not set it yet, so the CLI prints no request ID for them.

- **A failed artifact import** prints its job ID, a specific failure code and a customer-readable
  message, and `sema-app artifact import-status --job imp_...` returns `failure_code`,
  `failure_message` and `failure_docs`. The codes and their fixes are listed at
  `https://docs.semafore.app/errors#import-failures` and come from `pkg/appartifact/import_failure.go`.
  `import_failed` is now only for errors nobody has classified yet; every `import_failed` is worth a
  look and, once understood, a new code.

## Finding the log lines

With AWS credentials for the account in the process environment:

```bash
python3 infra/deploy/semafore_deploy.py logs --env prod --id req_J4OXBFL4ECDJN4E65W7EOLG4W7
python3 infra/deploy/semafore_deploy.py logs --env prod --id imp_<64 hex> --since 7d --json
```

It searches `/semaphore/staging/<env>/{api,controller,gateway}` for events containing the ID and
prints them oldest first, with role and log stream (host). It reads only; it needs
`logs:FilterLogEvents` on those groups. Log groups keep 30 days. A missing log group is reported;
credential or throttling errors stop the command with AWS's own message.

What carries which ID:

| Log line (`msg`) | Field | Where |
| --- | --- | --- |
| `organization API request completed` | `request_id`, `route`, `status` | api, every org request |
| `api request failed` (internal error behind a 503) | `request_id`, `error` | api |
| `public artifact import failed` | `job_id`, `org`, `app`, `failure_code`, `error` | api (the import runner) |
| `public artifact import refused: not enough scratch space` | `job_id`, `failure_code` | api |
| organization audit table `app_org_audit` | `request_id` | database |
| `worker agent log` (a prepared worker's own WARN/ERROR line) | `allocation_id`, `epoch`, `worker_level`, `worker_msg`, `worker_attrs` (with the line's `replica_id`, `error`, ...) | api |
| `worker agent log lines dropped` | `allocation_id`, `dropped` | api |

The server-side `error` field holds the real cause (for example the S3 error code); it never reaches
the customer.

## App output when a replica fails to start

A replica that exits or times out during start stores the last 64 KiB of its own stdout and
stderr with the failure (`org_start_tail`). It is shown by
`GET /v1/orgs/{org}/apps/{app}/revisions/{rev}/startup-log`, `sema-app app logs` and
`sema-app app diagnostics`. The worker keeps that tail in memory from the attached container
stream (`pkg/agent/output_tail.go`), so it no longer depends on `docker logs` answering within
the report's 5 s limit, or on the replica's lock, which a start holds for up to
`health.startup_timeout_s`. Live logs during a start come from the same buffer and from
following the container already created. Before 2026-12-16 both returned "busy" during a start
and the failure report dropped the error silently, which is why a crash-looping vLLM replica
showed `reason: process_exited` with an empty `tail`. The worker now logs
`startup failure output unavailable` at WARN when it still has nothing to attach.
Apps with runtime secrets still capture no output (ADR-067).

When the output names CUDA or the driver (for example `driver on your system is too old`),
compare the image's CUDA version with the worker's: the worker read and the console worker page
show `driver_version` and `cuda_version`, the newest CUDA the host driver supports (ADR-143).
Nebius GPU workers boot a CUDA 12 driver today.

## Alarms

`infra/terraform/staging/observability.tf` adds, for each of api, controller and gateway, a metric
filter counting `ERROR` and `WARN` lines (`{ $.level = "ERROR" }`) into namespace
`Semafore/<env>/ServiceLogs`, and an alarm on each:

- ERROR: 5 or more lines in a 5-minute period.
- WARN: 50 or more lines in each of two consecutive 5-minute periods.
- No data counts as OK. Alarms and recoveries go to SNS topic `<env>-service-log-alarms`; set
  `alarm_email` on the module to subscribe an address (AWS emails a confirmation link first).

Thresholds are `service_log_alarm_thresholds`. They are starting points: tune them after a week of
data. Not yet applied to stage or prod.

## Worker agent logs

GPU workers (Nebius H100) and CPU workers (AWS EC2) run `sema-app prepared-worker` from the user
data script in `pkg/provider/workerboot/boot.go`; its journal stays on the VM and dies with it.
Since this change the agent also keeps its own WARN and ERROR lines and sends them on its existing
authenticated agent link (`POST /v1/agent/agent_log`, the epoch credential), so they survive the VM:

- **Operators:** the API writes each line to its own log as `worker agent log` (at INFO, so the
  API's WARN/ERROR alarms keep measuring the API itself), with the allocation ID and the line's
  attributes. Find them with
  `python3 infra/deploy/semafore_deploy.py logs --env prod --id <allocation ID>` (or a replica ID,
  for lines that carry one). The allocation ID is the `allocation_id` of the app's runtime status
  (`GET /v1/orgs/<org>/apps/<app>?view=runtime`) and appears in the controller log.
- **Customers:** `sema-app app logs` and the console show the line's level and message only,
  as a `platform` line of their own app (`agent error: container start failed`), never the
  attributes. Lines go only to the organization whose revision the allocation runs, and use the
  existing 30-day app log retention.

Bounds: the agent keeps at most 60 lines a minute and 256 queued (the rest is counted and reported
as dropped), sends at most 64 lines every 5 seconds, and gives up on a batch after 5 refused sends.
The API logs at most 120 lines a minute per allocation and stores at most 64 KiB a minute per
allocation for the customer. Messages are cut at 256 bytes and attributes at 2 KiB, both redacted
(`pkg/diagnostics.Redact`). App container output keeps its own transport (`log_batch`, ADR-103).

Not covered yet:

- **A worker that never enrolls.** Lines before the first join wait in memory and are lost if the
  process exits before it joins (enrollment refused, runtime preflight failed). Capturing the VM's
  serial console before a launcher deletes a never-enrolled VM is the remaining fix (both
  providers expose it).
- **relay** and **analytics** hosts: their journals stay on the host.
- An API older than this change answers `agent_log` with 404; the agent then drops those lines
  after 5 tries and keeps working.

## Still to check live

- That the CloudWatch agent's journald collector delivers each slog line as the raw JSON message,
  so `{ $.level = "ERROR" }` matches. If it wraps events, the filters count nothing; check one
  event in the api group before relying on the alarms.
- That `aws logs filter-log-events --no-paginate --next-token` pages as the lookup expects
  (tested only against a fake).
- The new import failure codes against a real source: a 404 Hugging Face path, a private repo,
  and a manifest with a wrong sha256.
