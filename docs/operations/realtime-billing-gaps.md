# Realtime billing: known gaps and warm floors

## The accepted uncharged gap (orchestrator decision, 2026-12-17)

A realtime session is billed from its **recorded billing start**. The gateway retries a failed
start within seconds (1 s backoff, doubling up to the accrual interval). If the start is still
unrecorded when the session ends, for example because the database stayed unreachable or the
gateway died while retries kept failing, the session is **not charged**. We do not bill from
connect time instead: a charge must rest on a ledger record.

Each such session is:

- logged at error level by the gateway: `realtime session ended with its billing start
  unrecorded; it will not be charged`, with the session id;
- counted as `billing_start_unrecorded` in the gateway's one-a-minute `gateway admission
  summary` line;
- alarmed on by `<env>-billing-start-unrecorded` (Terraform `admission_alarms.tf`).

A gateway that dies outright logs nothing for its open sessions. Those sessions are swept and
settled to the gateway's last lease renewal, and are billed if their start was recorded.

Related controls, all off by default:

| Setting | Effect |
|---|---|
| `SEMA_REALTIME_PAID_ACCRUAL_FAILURE_CAP` / `_WINDOW` | close a paid session as `billing_unavailable` (close 1013) after N accrual failures in the window |
| `SEMA_REALTIME_STRICT_ACCRUAL_TOLERANCE` | stricter tolerance before a session counts as failing to accrue |
| `SEMA_GATEWAY_DB_OUTAGE_GRACE` (default 180 s; `0` restores the lease-only rule) | sessions ride a database outage this long; the gap is settled with the usual idempotency keys when the database returns |

## Warm floors for catalog models (orchestrator decision 2)

Preview models stay scale-to-zero. Warm capacity is opt-in:

- **A whole serving tier:** start the controller with `--catalog-warm-tiers tuned`
  (comma-separated, `preview` or `tuned`), `--catalog-min-warm N` and optionally
  `--catalog-headroom-percent P`. Empty by default: no tier is warm.
- **One model (a named pilot):** set `scaling.min_warm` (and optionally
  `scaling.headroom_percent`, 0-100) in that model's app spec and redeploy it. The per-model
  value applies regardless of the tier flags, so a preview pilot can be warm while the rest of
  the preview tier stays at zero. Remove it, or set it to 0, when the pilot ends.

A warm replica is billed GPU time with no customer behind it; count it against the pilot's
budget (docs: pricing margin rule).

## The tail of an outage longer than the grace

When a member's lease lapses past `SEMA_GATEWAY_DB_OUTAGE_GRACE`, its sessions are settled to
its **last successful renewal**, as before the grace existed. Service delivered between that
renewal and the close (at most the grace, 180 s by default) is not charged. Within the grace
nothing is lost: the member renews when the database returns and its sessions bill on.
