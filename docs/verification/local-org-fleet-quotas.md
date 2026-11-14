# Organization fleet quotas and retire cooldown (CORE-05b, part 1)

On 2026-11-14 the allocator gained operator-owned per-organization fleet limits and the scaler
gained a retire cooldown. The checkout was `c8be775` with the uncommitted CORE-05a part 2 and
CORE-05d part 1 changes. Tests used PostgreSQL 17.11 with an injected provider. No cloud resource
was used.

## Already in place

These parts of CORE-05b were already in place and were not changed:

- **Demand:** desired replicas come from sessions held on the active revision, live waiters,
  the declared sessions per replica, the warm floor and the maximum.
- **Pending starts:** they count toward supply, because intent and unknown allocations are
  supply.
- **App bounds:** pending, unknown and terminating allocations count against the app and
  cluster bounds.
- **Idle retirement:** it uses an atomic state change on one empty replica at a time.

## What changed

- **Recorded price.** A reservation now records `hourly_cost_micros`. It is the controller's
  configured price for the allocation plus its GPUs: `--instance-hourly-cost-micros` and
  `--gpu-hourly-cost-micros`, or `AllocatorConfig.Pricing`.
- **Fleet limits.** [Migration 0034](../../infra/migrations/0034_org_fleet_limits.sql) adds
  `app_org_fleet_limits` with four limits, applied across clusters:
  - `max_allocations` and `max_gpus`;
  - `max_hourly_cost_micros`;
  - `max_creates_per_minute`.

  Zero or NULL means unlimited. Lowering a limit never stops live allocations; it applies to new
  creates.
- **Enforcement under a lock.** A prepared create takes a per-organization advisory lock before
  the per-app lock, always in that order. It then sums the organization's `intent`, `running`,
  `unknown` and `terminating` allocations from their recorded reservations. An ambiguous create
  or an unconfirmed release therefore still holds quota. A create that would exceed a limit is
  refused with `ErrOrgQuota` before anything reaches the provider. The
  [scaler](../../pkg/directory/appdir/scaler_prepared.go) counts both scale-out and surge
  refusals as `QuotaRefused` and retries on a later pass.
- **Operator API.** Through `PUT` and `GET /v1/operator/orgs/{org}/fleet-limits`, with the admin
  token only, the operator sets limits (supplied fields only; zero clears one) and reads limits
  with current usage. Each change is audited as `fleet_limit.set`.
- **Release reasons.** Every release records why (`operator`, `stale`, `dead` or `idle`) and
  when (`release_reason`, `released_at`).
- **Retire cooldown.** With `ScalerConfig.RetireCooldown` (two minutes by default under
  `RunScaler`), no idle replica of an app is retired within the cooldown after that app's last
  create or idle retirement. Demand that comes and goes does not flap capacity.

## Evidence

| Test | Observed result |
| --- | --- |
| [Quota decision](../../pkg/directory/appdir/org_fleet_limits_test.go) | A table test bounds allocations, GPUs, cost and create rate at their exact edges, and imposes no limit when none is set. |
| Fleet limits | With `max_allocations` 1, queued demand and a staged candidate were both refused (`QuotaRefused: 2`), and the provider saw no create. With room for one more by cost, the scale-out was admitted and the surge refused. A create rate of 2 per minute refused the next create until the earlier creates aged out. The fleet view reported 3 allocations and 3,000,000 micros per hour. A release whose termination kept failing still counted, and it recorded the `operator` reason. Clearing every limit removed the row. An empty update and an unknown organization were refused. |
| Retire cooldown | Idle surplus created within the cooldown was kept, then retired once the create aged out, recording `idle`. After demand returned and left again, a recent idle retirement held the next one back until it aged out. |
| [Operator API](../../pkg/appapi/fleet_limits_test.go) | An organization owner was refused (401). Empty, negative and unknown-field bodies were refused (400), and an unknown organization returned 404. A set and a partial update changed only the supplied fields, the read returned limits and usage, and zeros cleared the limits. |

Three mutations were each caught: skipping the quota check, counting only running allocations
as usage, and disabling the cooldown. The full `go test -race ./...` passed with PostgreSQL,
MinIO, Docker and the compiled binary. Every PostgreSQL run used the registered local job
wrapper with cleanup confirmed.

## Not covered yet

- **Queue limits.** There are no per-app or per-organization limits on waiters. Session admission
  is still bounded by the existing `max_held` session limits and grant expiry.
- **Operation limits** on concurrent deployments or rollouts.
- **Per-GPU-type limits** and per-app fleet limits. Limits are per organization and count GPUs
  of any type.
- **Fairness** between organizations competing for the cluster cap: passes allocate in app order
  until the cluster cap is reached.
- **Price source.** Prices are operator configuration, not provider billing data. The hosted
  CPU run should set them and compare them with the bill.
