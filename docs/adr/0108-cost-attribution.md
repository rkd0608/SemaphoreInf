# ADR-108 Cost attribution from the allocation ledger

Status: accepted 2026-11-20 for P22-A5.

## Context

P22-A5 needs, for the console's Usage and cost page and the CLI, "each worker's billed time at
its profile price, split across the session-minutes it served, with the rest shown as idle warm
cost; budgets with alerts". Acceptance: cost per session-minute and idle cost add up to the
providers' billed time.

The operator already declares one hourly price per catalog placement
(`appdir.Pricing.InstanceMicrosPerHour` and `GPUMicrosPerHour`), and the allocator freezes the
resulting `hourly_cost_micros` into each allocation's reservation JSON before any create call
(ADR-080, CORE-05a). `app_allocations` keeps the intent time, every state change and the
terminal time; `app_usage` keeps exactly-once settled session minutes per session; sessions
carry their allocation. Provider invoices are not available locally, and ADR-084 already says
phase prices are elapsed-time estimates that can differ from provider billing.

## Decision

1. **The ledger is the only input.** A worker's billed interval is half-open
   `[created_at, end)` with `end` = `updated_at` when the ledger state is `terminated`,
   `absent` or `failed`, else the read's `clock_timestamp()`. Reads take the directory clock,
   the same authority ADR-084 uses, so a read is reproducible and never mixes host clocks.
   No provider API is called and no invoice is implied.

2. **The price is the allocation's frozen reservation.** `reservation.hourly_cost_micros` is
   read back, never recomputed from today's catalog, so a catalog price edit cannot rewrite
   history. A row without a price contributes zero cost and is counted in `unpriced`.

3. **Cost is attributed per wall-clock minute.** The billed interval is clipped to the query
   window and walked in minute buckets. Each bucket's cost is split equally among the settled
   sessions whose `app_usage` interval `[started_at, ended_at)` overlaps it; a bucket with no
   overlapping session is **idle warm**. Therefore
   `session_micros + idle_micros = billed_micros` for every row, by construction, and packing
   concurrent sessions divides a minute's cost rather than charging it twice.

4. **Money is integer micro-units** (millionths of the operator's currency). A bucket's cost is
   floored to a micro; the whole allocated interval's cost is floored once, and bucket costs are
   assigned so the sum equals that floor (the last bucket absorbs the remainder). Floats appear
   only as derived rates (`micros_per_session_minute`, GPU-hours), never as the primary number.

5. **The window is a fixed preset** (`1h`, `6h`, `24h`, `7d`, `30d`), clipped to at most 31 days,
   exactly like the usage report; the console maps its range control to the same values. Reads
   are organization-scoped `apps:read` and app-scoped keys are held to their app, as ADR-102.

6. **Budgets are operator-owned, period spend limits with in-band alerts.** One row per
   organization and optional app, monthly, with an alert percentage (default 80). A controller
   pass (the same loop as the event shipper) compares the current period's spend with each
   budget and writes a `cost.budget` outbox event the first time spend crosses the alert
   percentage and again when it reaches the limit; the row records the period and level already
   alerted so restarts and multiple controllers never repeat an alert. The event rides the
   existing live stream and is visible in activity and on the Usage page. Alerts do not block
   creation; enforcement stays a separate decision (ADR-072 already covers rate and fleet caps).

## Consequences

- The console's spend numbers are auditable from three tables and never drift from the session
  minutes the customer is billed for.
- Idle warm cost is a first-class number, so a warm floor that is too high is visible.
- A worker's minute with two concurrent sessions costs each half of that minute. A single-session
  profile is therefore exactly `worker minutes = session minutes + idle minutes`.
- Provider minimum charges, storage, network, control-plane and reserved-but-unused capacity are
  outside this number and must be reported separately (ADR-084 keeps that boundary).
- Deleting or pruning allocations would break history; the existing retention policy already
  keeps the ledger. Cost reads stay bounded by the 31-day window and a 1,000-row group limit.
