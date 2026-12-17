# Service level objectives

Written 2026-12-16, after a customer-style vLLM deploy on prod took more than two hours and
several attempts. Applies to the permanent `stage` and `prod` environments. These are initial
objectives: they are set from what the platform should do today, not from history, and are
reviewed after four weeks of measurement. Nothing here is a customer-facing commitment (SLA).

Each objective has an error budget over a rolling 28 days. While a budget is spent, release work
goes to the cause before new features (the release pipeline itself is not frozen; see the release
pipeline notes in AGENTS.md).

## 1. Deploy succeeds on the first try

**Objective: 90% of deploys reach a ready replica on the first try** (target 97% once the
cold-start and crash-loop work has shipped).

A deploy is one new organization revision: `sema-app deploy`, `deployment stage` plus promote, or
the console. It succeeds on the first try when all of these hold:

- a replica of that revision becomes ready within its class's time bound (section 2, p95 column),
- no replica of that revision failed to start in a **platform phase** before that, and
- the customer made no newer revision of the app before that (a redeploy is a retry).

Platform phases are `image_pull`, `worker_configuration`, `artifact_verification`,
`secret_delivery`, `container_creation`, `image_verification` and `mount_verification`
(`pkg/appcontrol/startup.go`). Failures in `spec_validation`, `application_startup` and
`application_warmup` are the app's own; they are reported separately (section 4) and do not
spend this budget, unless the cause turns out to be the platform (for example a CUDA driver too
old for the image, ADR-143), in which case the incident review moves them.

Excluded: revisions superseded by the customer within 2 minutes (a typo fixed at once), and
organizations marked internal test (`pilot`, `smoke`).

Measurement (read-only, on the database; run by an operator or a scheduled job):

```sql
WITH deploys AS (
  SELECT v.org_id, v.app, v.revision_id, v.created_at,
         CASE WHEN COALESCE((v.spec->'gpu'->>'count')::int, 0) = 0 THEN 'cpu'
              WHEN COALESCE((v.spec->'gpu'->>'count')::int, 0) > 1
                OR (SELECT COALESCE(sum((f->>'size')::bigint), 0)
                    FROM jsonb_array_elements(COALESCE(v.spec->'artifacts'->'files', '[]')) f) >= 20 * 1024^3
              THEN 'gpu-large' ELSE 'gpu-small' END AS class,
         (SELECT min(n.created_at) FROM app_org_revisions n
          WHERE n.org_id = v.org_id AND n.app = v.app AND n.created_at > v.created_at) AS superseded_at
  FROM app_org_revisions v
  WHERE v.created_at >= now() - interval '28 days'
), outcome AS (
  SELECT d.*,
         (SELECT min(t.at) FROM app_replica_timeline t JOIN app_replicas r USING (replica_id)
          WHERE r.org_revision_id = d.revision_id AND t.kind = 'state' AND t.name = 'ready') AS first_ready,
         (SELECT min(r.org_start_failed_at) FROM app_replicas r
          WHERE r.org_revision_id = d.revision_id AND r.org_start_failed
            AND r.org_start_phase IN ('image_pull', 'worker_configuration', 'artifact_verification',
                'secret_delivery', 'container_creation', 'image_verification', 'mount_verification'))
           AS platform_failure
  FROM deploys d
  WHERE d.superseded_at IS NULL OR d.superseded_at > d.created_at + interval '2 minutes'
)
SELECT class, count(*) AS deploys,
       count(*) FILTER (WHERE first_ready IS NOT NULL
         AND first_ready <= created_at + CASE class WHEN 'cpu' THEN interval '3 minutes'
                                                    WHEN 'gpu-small' THEN interval '10 minutes'
                                                    ELSE interval '25 minutes' END
         AND (platform_failure IS NULL OR platform_failure > first_ready)
         AND (superseded_at IS NULL OR superseded_at > first_ready)) AS first_try
FROM outcome GROUP BY class;
```

The CLI also records each deploy's phases (`api_stage`, wait, promote) in its trace; the server
query above is the source of truth because it also sees console and API deploys.

## 2. Time to first ready replica, by app class

From the revision's creation to the first replica of it reaching `ready`
(`app_replica_timeline`, `kind='state'`, `name='ready'`), with machines started on demand
(no warm pool). The launch steps in between are already recorded per allocation
(`app_allocation_timeline`, the console's "cold start by step" card, `pkg/directory/appdir/cold_start.go`),
so a slow deploy can be attributed to a step.

| Class | Definition (from the revision spec) | p50 | p95 |
| --- | --- | --- | --- |
| `cpu` | `gpu.count` = 0 | 1 min | 3 min |
| `gpu-small` | 1 GPU, artifact files under 20 GiB in total | 5 min | 10 min |
| `gpu-large` | more than 1 GPU, or artifact files of 20 GiB or more | 12 min | 25 min |

**Objective: the p95 of each class stays within its bound over 28 days.** The 2026-12-16 deploy
(over two hours) would have been many times over the `gpu-large` bound. GPU capacity waits
(no machine available from the provider) are counted: a customer waits either way. They are also
reported apart (`provider_running` minus allocation `created_at`), so a capacity shortage is not
mistaken for a slow platform.

Measurement: the `first_ready - created_at` column of the query in section 1, percentiles per
class (`percentile_cont(0.5|0.95) WITHIN GROUP (ORDER BY first_ready - created_at)`), over
revisions that reached ready. Revisions that never became ready count as over the bound.

## 3. API availability

**Objective: 99.9% of minutes, the public API answers** (about 43 minutes of budget in 30 days).

A minute is good when the Route 53 health check of `https://<api>/v1/auth/providers` (a request
that needs no database, `infra/terraform/staging/alarms.tf`) passes from the majority of its
checker regions. `/v1/auth/providers` is also what the CLI and console call before signing in, so
it is the first thing a customer sees failing.

A second, request-based measure is reported next to it: the share of requests through the public
balancer that did not end in a 5xx (`AWS/ApplicationELB` `HTTPCode_Target_5XX_Count`,
`HTTPCode_ELB_5XX_Count` and `RequestCount`, target group `public-api`). Objective 99.5% of
requests over 28 days.

Measurement: CloudWatch, `AWS/Route53` `HealthCheckPercentageHealthy` (us-east-1) at 1-minute
period; a minute is good when the value is 50 or more. The `<env>-api-unreachable` alarm
pages on the same check after 2 bad minutes out of 3.

Not measured by this objective: the gateway (customer app traffic) and the console. Their
objectives follow once the API one has a month of data; the gateway's will be per protocol
(HTTP, WebSocket, WebRTC).

## 4. Reported, without an objective yet

- App-caused start failures per revision (phases `spec_validation`, `application_startup`,
  `application_warmup`). A high rate means the docs or `sema-app deploy`'s preflight should
  catch the mistake earlier.
- GPU machines running with no ready replica for 20 minutes or more (the controller's
  `fleet health summary`, alarm `<env>-gpu-machine-unready`). This is spend with no service.
- Release failures (`semafore-release-<env>-failed`).

## Where the numbers go

Until a scheduled job exists, an operator runs the section 1 query weekly against the stage and
prod databases (read-only) and records the four numbers in the weekly operations note. The
next step is a controller job that writes the same aggregates to CloudWatch as metrics (it already
logs the fleet health summary every minute, `cmd/sema-app/health_summary.go`), so the objectives get
dashboards and burn-rate alarms. That job is not built.

## Proposal: a public status page (not built)

Goal: a customer can tell "is it me or Semafore?" without asking.

- **Where:** `status.semafore.app`, a static page in an S3 bucket behind CloudFront in a
  different Region from the platform (us-east-1), so it stays up when eu-north-1 or the API is down.
- **What it shows:** four components, each operational / degraded / outage: API (section 3's
  health check), Deploys (section 1 over the last hour), App traffic (gateway 5xx rate and the
  gateway health checks), Console. Below them, open incidents and the last 90 days of history.
  Nothing per customer and no capacity numbers.
- **How it updates:** automatically from the same alarms (an SNS subscription to a small Lambda
  that rewrites `status.json`), plus an operator command to open, update and close an incident
  with a short text (`semafore_deploy.py status-page incident ...`). Automatic updates may only
  degrade a component; recovery to operational is automatic only for the API check, the rest is
  an operator decision, to avoid flapping.
- **Notifications:** RSS and email subscriptions in a later step.
- **Build vs buy:** a hosted status page product would take an afternoon but adds a vendor
  holding customer email addresses; the static page above is about two days of work and
  reuses the alarms. Recommendation: static page, decide after the alarms have run for two weeks
  and their noise level is known.
- **Cost:** a few dollars a month (S3, CloudFront, one Lambda), plus the Route 53 health checks
  that already back the API alarm.
