# Plan 39 B8 — Charging dedicated deployments per replica-second (design)

Status — **design only, 2026-12-17**, for Plan 39 R0; the user answered §8 the same day (§9). Nothing here is built. Building it is R4
(after the paid-run and prod items it depends on).

## 1. Problem

Plan 39 §3.6 says a dedicated deployment pays **per replica-second of GPU time (GPU count ×
seconds)** and nothing per session. Today nothing charges a customer for GPU time:

- **Cost attribution** (ADR-108, migration 0065, `pkg/directory/appdir/costs.go`) computes *our*
  cost: each allocation from `created_at` to its terminal `updated_at`, priced at the hourly cost
  frozen in `app_allocations.reservation` (`hourly_cost_micros`, `gpu_count`), split across the
  sessions that overlapped each minute. It is a read model. It writes nothing.
- **The credit ledger** (migration 0096, `pkg/directory/appdir/model_credit.go`) charges a
  customer: prepaid micro-USD per org, holds taken under the account row lock, settled to
  `charged` or `not_charged`, one append-only `app_org_credit_entries` row per outcome. It only
  knows Model API requests (`model`, `characters`, `audio_ms`).

B8 joins the two: the allocation ledger says how long which GPUs ran; the credit ledger takes the
money.

## 2. What is billed

| Question | Proposal |
|---|---|
| Which allocations | Every allocation of an app in a **customer org**, for an app marked `billing: dedicated` (a deploy-dedicated copy, or any customer GPU app once the user decides, §8 Q1). Never the Semafore org: catalog previews are billed per connected second instead. |
| Unit | **GPU-seconds** = `gpu_count` (from the frozen reservation) × billable seconds. |
| Billable interval | **Replica ready → allocation released** (recommended, §8 Q2). Not boot, image pull, weight download or model load, and never a start that failed. Cost attribution keeps counting the whole provider interval as our cost, so the difference (cold start, failed starts) is visible as our overhead, not the customer's. |
| Price | A **customer price per GPU-hour per GPU type**, versioned, frozen onto the allocation at ready (as the reservation freezes our cost at intent). Never derived at read time from a mutable table. |
| Rounding | Per second, rounded down, no minimum (same rule as §3.6 sessions). |
| Sessions | Sessions on a dedicated app are metered (B1 path) but not charged. |

## 3. Data model (one migration, numbered at build time)

```sql
-- Customer GPU price list. A price is immutable once used: a change is a new row.
CREATE TABLE app_gpu_prices (
    price_id        TEXT PRIMARY KEY,
    gpu_type        TEXT NOT NULL,            -- matches the placement's GPU type (e.g. h100-80gb)
    micros_per_gpu_hour BIGINT NOT NULL CHECK (micros_per_gpu_hour > 0),
    effective_from  TIMESTAMPTZ NOT NULL,
    UNIQUE (gpu_type, effective_from)
);

-- Billing state per allocation, written by the meter in the same transaction as the ledger row.
ALTER TABLE app_allocations
    ADD COLUMN billing_price_id  TEXT REFERENCES app_gpu_prices(price_id),
    ADD COLUMN billable_from     TIMESTAMPTZ,   -- first ready; NULL = never billable
    ADD COLUMN billed_until      TIMESTAMPTZ;   -- end of the last charged interval

-- The ledger learns compute charges. Existing rows and constraints keep their meaning.
ALTER TABLE app_org_credit_entries
    DROP CONSTRAINT app_org_credit_entries_kind_check,
    ADD  CONSTRAINT app_org_credit_entries_kind_check CHECK (kind IN ('credit','charge','compute')),
    ADD COLUMN app           TEXT NOT NULL DEFAULT '',
    ADD COLUMN allocation_id TEXT NOT NULL DEFAULT '',
    ADD COLUMN gpu_ms        BIGINT NOT NULL DEFAULT 0 CHECK (gpu_ms >= 0);
ALTER TABLE app_org_credit_holds ADD COLUMN allocation_id TEXT NOT NULL DEFAULT '';
```

`ref` stays the idempotency key: `compute:<allocation_id>:<billed_until as unix ms>`. The existing
unique index `(org_id, ref) WHERE ref <> ''` makes a repeated tick a no-op.

## 4. The meter

One loop on every API host, singleton by `pg_try_advisory_xact_lock` per org (any host may run it,
as the sweeper does). Every **60 s**, per billable allocation, in **one transaction** under the
account row lock (`lockCreditAccount`):

1. `end = min(now, allocation end)`; interval = `[billed_until or billable_from, end)`.
2. `amount = floor(gpu_count × interval_ms × micros_per_gpu_hour / 3_600_000)`.
3. Commit the allocation's running hold for that amount (hold → `compute` / `charged` entry with
   `gpu_ms`, `app`, `allocation_id`), set `billed_until = end`.
4. If the allocation is still live, place the **next hold** for 10 minutes of its GPU time.
5. A terminated allocation settles its last interval, releases any remainder of the hold and is
   done.

Prepaid holds keep the 0096 invariant `held ≤ balance`, so concurrent Model API requests and
compute charges can never spend the same credit twice.

## 5. Running out of credit

- **Warn** (outbox event `billing.credit_low`, console banner) when the next hold would leave less
  than 30 minutes of the org's current GPU burn.
- **Cannot place the next hold** → the org's dedicated apps go to `suspended` with reason
  `insufficient_credits` (the existing suspend path, which releases the GPUs). The interval already
  run is charged from the existing hold, so the balance never goes negative.
- A monthly limit (`monthly_limit_micros`) is enforced the same way.

Whether a grace period applies before suspension is the user's call (§8 Q4).

## 6. Reads

- `GET /v1/orgs/{org}/billing/entries` shows compute rows beside credit and Model API rows.
- Cost attribution gains a `revenue_micros` column per app and revision (sum of compute entries in
  the window), so `revenue − billed cost` is the margin per dedicated app, and for the Semafore
  org, per catalog model (Plan 39 §3.6 "caller pays, owner runs").

## 7. Tests (R4)

Table-driven Go tests on local Postgres, `go test -race`:

- One allocation ready for 90.5 s at 2 GPUs and $3/GPU-hour → `floor(2 × 90500 × 3e6 / 3.6e6)` µ$.
- A start that fails before ready is charged nothing; cost attribution still shows its cost.
- A repeated or concurrent tick writes one entry per interval (ref idempotency).
- Credit exhausted mid-run → last interval charged from the hold, app suspended, balance ≥ 0.
- A Model API request and a compute tick racing for the last credit: exactly one wins.
- The Semafore org is never charged compute.

## 8. Questions for the user

1. **Scope.** Only "deploy dedicated" copies of catalog models, or every customer GPU app (which
   today runs free of charge)?
2. **Billable start.** Ready → release (recommended: the customer never pays for our 20-minute
   cold starts or the 45 failed starts of 2026-12-17), or allocation → release (what we pay)?
3. **Price list.** Customer price per GPU-hour per GPU type: cost-plus on a reviewed provider
   price, and at what margin? No reviewed H100 price exists in `infra/provider-catalog`.
4. **Out of credit.** Suspend at once, or after a grace period (for example 15 minutes) with the
   shortfall owed?
5. **Postpaid.** Prepaid credit only for now, or invoicing for some customers later?

## 9. Answers (user, 2026-12-17)

1. **Scope: every customer GPU app** is charged per GPU-second, not only dedicated copies of
   catalog models. Customers running free today need notice before charging starts. Never the
   Semafore org's own catalog apps (billed per connected second instead).
2. **Billable start: replica ready → allocation released.** Cold starts and failed starts are ours.
3. **Price: margin rule, not a fixed markup.**
   - Dedicated GPU time targets a **50% gross margin** (price ≈ 2× our reviewed cost per GPU-hour)
     with a **40% floor**.
   - If 50% would price us above the public range for that GPU (H100 list prices seen
     2026-12-17 via third-party trackers: Modal ~$3.95, fal $4.50, Together dedicated and Replicate
     $5.49, Baseten $6.50), compete on our cost and utilisation, never below the 40% floor.
   - Catalog models on tuned engines target **70%+**; the company aims for **~60%** blended.
   - Exact prices per GPU type wait for a reviewed provider quote (no reviewed H100 price exists
     in `infra/provider-catalog`).
4. **Out of credit: warn, then a 15-minute grace** at zero balance; the shortfall is owed and taken
   from the next top-up; then suspend (releases the GPUs). §5 changes accordingly: the balance may
   go negative by at most 15 minutes of the org's GPU burn.
5. **Prepaid only at launch; invoicing later** for approved companies when one asks. The ledger
   design leaves room for a per-org credit limit.
