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

## 10. Built locally (2026-12-17)

Built to §2–§7 as amended by §9, on local Postgres only. Nothing deployed; no organization is
charged until an operator turns charging on for it.

**What exists**

- Migration `0107_compute_billing.sql`:
  - `app_gpu_prices`: versioned, immutable; each row carries the reviewed cost it was set against,
    and the schema enforces the 40% margin floor (`3 × price ≥ 5 × cost`). No prices are seeded:
    exact prices wait for a reviewed provider quote (§9 Q3).
  - `app_organizations.compute_billing_from`: NULL by default, so **every current customer,
    and the Semafore org, is free until an operator sets it** after giving notice.
  - `app_allocations.billable_from`: set by a trigger the first time one of the allocation's
    replicas reaches `ready`. Readiness checks that refuse a row never fire it.
  - `billed_until` and `billing_price_id` on allocations, and `released_at`: set once, by a
    trigger, when the allocation first reaches a terminal state. Billing ends there, never at
    `updated_at`, which epoch bumps and other writers move on terminal rows.
  - The ledger gains `kind='compute'` with `app`, `allocation_id`, `gpu_ms` and `price_id`.
  - Accounts gain `credit_limit_micros` (0 = prepaid; room for postpaid, §9 Q5) and the warning,
    grace and suspension timestamps. The balance may now go negative, by at most the grace
    period's GPU time.
- `appdir.MeterCompute` (`pkg/directory/appdir/compute_billing.go`), run once a minute by every
  controller (`cmd/sema-app/compute_meter.go`):
  - Per organization it charges each allocation's whole seconds since its last charge, from
    max(ready, org start) to release or now.
  - It writes one `compute` entry per interval, ref `compute:<allocation>:<end ms>`, so repeated
    or concurrent passes never double-charge.
  - The price is frozen when the allocation's billing starts.
  - A live allocation is charged up to 10 seconds before now, so a release whose transaction
    commits a few seconds late is never charged past its release.
  - Each organization is metered in its own transaction with its own 10-second timeout. One
    that fails is reported (`failed` in the meter report) and retried the next minute; the rest
    are still charged.
- Out of credit (§9 Q4):
  - `billing.credit_low` once, when available credit covers less than 30 minutes of current burn.
  - At or below zero: `billing.credit_exhausted` and a 15-minute grace period.
  - Then the billed apps are set to `admission_mode='suspended'` (audited, reason
    `insufficient_credits`, `billing.apps_suspended`), and the controller releases their GPUs.
  - A top-up pays what is owed first and clears the warning and grace state.
  - While credit is owed, Model API requests are refused.
- Reads:
  - `CreditAccount` shows `owed_micros` and `compute_grace_ends_at`.
  - Ledger entries show compute rows with `app`, `allocation_id` and `gpu_seconds`.
  - Month spend counts compute charges, so the monthly limit covers GPU time too.
  - Cost attribution shows `revenue_micros` beside billed cost, per app and revision.
- Operator API (admin token): `GET`/`POST /v1/operator/gpu-prices` and
  `PUT /v1/operator/orgs/{org}/compute-billing` with `{"from": RFC 3339 | null}`. Neither a price
  nor a charging start may be in the past.

**Where the build differs from §4–§5, and why**

- **No forward 10-minute hold.** Each minute is charged directly after it runs. §9 Q4 lets the
  balance go negative during grace, so a forward hold would protect nothing. It would only block
  Model API requests on credit that compute might never use.
- **Price at billing start, not at ready.** An allocation that became ready before its org was
  switched on, or before a price existed for its GPU type, is priced when its billing actually
  starts. Time before that is never charged backwards.
- **GPU time before a price exists is free.** A running GPU allocation with no price is held, and
  charged from the moment a price for its type takes effect, never before. A CPU allocation, or a
  GPU allocation released before any price took effect, is never charged. Both are counted as
  `unpriced` in the meter report.
- **A grace period ends when nothing billed runs.** An app started later while credit is still
  short gets its own full 15 minutes.
- **Suspended apps stay suspended after a top-up.** The customer, or an operator, resumes them;
  nothing resumes automatically.

**Tests** (local PG, `-race`):

- `pkg/directory/appdir/compute_billing_test.go`:
  - exact arithmetic, with the §7 design example;
  - ready → release, charged once across repeated and four concurrent passes;
  - a failed start costs us but not the customer;
  - off until the operator starts it, with no backdating;
  - unpriced and CPU time free;
  - grace → suspend → top-up pays the shortfall;
  - one low-credit warning;
  - the ready trigger;
  - price and charging-start validation.
- `pkg/appapi/compute_billing_test.go`: the operator routes, including that members are refused.

**Still to do before charging anyone**

- A reviewed provider quote, then one price per GPU type through the operator API.
- Notice to current customers, then `compute-billing` per org.
- Console display of owed credit and grace, and of the suspension reason.
- The prod metering check (B1), which waits for the user's approval.
