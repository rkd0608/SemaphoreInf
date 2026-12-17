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

## Gap: worker host and agent logs do not reach CloudWatch

Only the api, controller and gateway journals are shipped (the CloudWatch agent configured in
`infra/staging/service-bootstrap.sh`, behind `central_service_logs`). Not shipped today:

- **GPU workers (Nebius H100)** and **CPU workers (AWS EC2)**: the worker agent runs from the user
  data script in `pkg/provider/workerboot/boot.go` (`sema prepared-worker ...`). Its output goes to
  the VM's cloud-init log and serial console only and is lost when the VM is deleted. Customer app
  output does reach the platform (`sema-app app logs`), but the agent's own enrollment, artifact
  verification and container start errors do not.
- **relay** and **analytics** hosts: their journals stay on the host.

Proposal, for review before any change to worker boot:

1. **Agent-forwarded platform log (preferred).** The agent already holds an authenticated link to
   the API and already forwards app output in batches. Add a bounded, rate-limited stream of the
   agent's own WARN/ERROR lines (with allocation, replica and job IDs) on that link, stored with a
   short retention and written to the api log group by the API, so `logs --id` finds them with
   no cloud credentials on the worker. This works the same on Nebius and AWS and adds no egress
   path or secret to the VM.
2. **Cloud-native shipping.** On AWS CPU workers, install the CloudWatch agent with an instance
   role limited to one `/semaphore/staging/<env>/worker` group. On Nebius, ship to Nebius Logging
   or to CloudWatch with a write-only key. This needs credentials on tenant-adjacent hosts and a
   second path per provider, so it is the fallback.
3. **Boot-failure capture regardless.** Before a launcher deletes a VM that never enrolled, read
   its serial console output (both providers expose it) and log the last lines with the allocation
   ID. This covers the "worker never became ready" case that options 1 and 2 cannot, because the
   agent may never have started.

## Still to check live

- That the CloudWatch agent's journald collector delivers each slog line as the raw JSON message,
  so `{ $.level = "ERROR" }` matches. If it wraps events, the filters count nothing; check one
  event in the api group before relying on the alarms.
- That `aws logs filter-log-events --no-paginate --next-token` pages as the lookup expects
  (tested only against a fake).
- The new import failure codes against a real source: a 404 Hugging Face path, a private repo,
  and a manifest with a wrong sha256.
