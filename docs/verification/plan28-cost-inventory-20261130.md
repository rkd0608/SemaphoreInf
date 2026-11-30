# Plan 28: explicit cost inventory and combined campaign draft

2026-11-30 ET. The prepared CPU lifecycle gate passed in operator run `IArW0z`.
The next offline slice adds a quote/meter compiler and a combined campaign draft.
No provider was queried, resource created or paid run started by this slice.

## Accounting implementation

`infra/localstack/cost_inventory.py` accepts local frozen inventory and meter JSON.
It requires explicit worker compute/storage, artifact preparation/transfer/storage,
gateway, API/controller, database, load generator, observability, worker bake and
retained-resource categories. Each component declares serving/test scope and a
billing dimension. Nonapplicable categories need a reason and evidence reference.

Quotes retain their original evidence, currency, validity interval, integer monetary
amount and billing unit. Supported units are resource-seconds, GiB-seconds,
byte-seconds, bytes, requests and fixed quantities. Exact rational arithmetic rounds
once per component. Shared allocations remain explicit in the existing accounting
records, including any unallocated balance.

Meters bind to a separately supplied resource inventory, resource identity and
interval. Every declared interval needs full coverage. Missing rates, an unmetered
resource or partial coverage exclude that entire component from priced totals and
produce explicit gaps. Overlapping charges for one resource/billing dimension are
rejected, including warm/serving double counting. A partial priced total is not the
complete campaign cost.

Observed costs and retention projections have distinct input bases/windows.
Projected costs cannot qualify observed useful-minute economics. Attaching estimates
requires matching accounting window, currency and component IDs, and refuses to
append them over a different existing allocation ledger or invoice cost set.
Outputs retain input digests, quotes, resource intervals, raw meters and exact costs.

Example invocation, using separately prepared input files:

```sh
infra/validation/.venv/bin/python infra/localstack/cost_inventory.py \
  --inventory /tmp/frozen-cost-inventory.json \
  --meters /tmp/observed-resource-meters.json \
  --records /tmp/lifecycle-accounting-records.json \
  --out /tmp/compiled-campaign-accounting.json
```

The optional records join runs the existing useful-minute economics report. Its
`accounting_records` output can feed the existing capacity comparison. Output writes
are private and exclusive. This compiler trusts the supplied resource inventory and
evidence references; explicit categories do not certify complete provider discovery,
invoice reconciliation or fixture quality. Every generated monetary cost is labeled
`estimate`. Test prices are synthetic; there is no actual campaign estimate yet.

## Combined campaign draft

`docs/plan/28-campaign-draft-20261130.json` has 13 coverage rows: preflight,
product/identity, security, delivery, session path, recycle, capacity, load, faults,
soak, closeout, Plan 25 D4 and service-role idle-transaction timeouts. It links narrow
local evidence while leaving execution adapters, sample counts and hosted results
unresolved. The 30/180/900-second durations remain proposals.

`launch_ready` is false. The current launcher still has fixed phase1/phase2 lanes;
there is no combined dispatcher. Exact source delta against Phase 2b, workload
quality fixtures, topology/caps, current quotes, automatic resource meters, retained
costs and the fresh hosted worker bake remain prerequisites. After implementation,
the complete campaign needs local rehearsal and exact-diff review before a costed
freeze and fresh paid authorization. Existing kept-stack instructions still apply.

## Verification

The selected offline gate passed **118 Python checks**, including 23 accounting
checks for interval gaps, missing resources/rates, double charging, quote validity,
currency/units, rounding, projections and ledger collisions. The CLI fixture keeps
missing prices visible. Ruff formatting/lint and shell syntax checks passed. The
operator wrapper now includes these accounting checks in its Python gate.

These offline additions postdate `IArW0z` and do not change its historical source
inventory. That run separately passed 98 selected Go cases, 56 loadtest cases and
95 Python checks, with the real prepared CPU lifecycle and verified cleanup.
[CPU lifecycle evidence](plan28-prepared-capacity-20261130.md).

[Source and test record](plan28-cost-inventory-20261130.json).
