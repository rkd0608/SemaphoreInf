# Native combined dispatch and retained inventory

2026-12-01 ET. Local implementation and simulated provider verification only.
No provider calls, provisioning, GPU bake or paid launch occurred.

## Native execution path

`infra/localstack/plan28_dispatch.py` binds an explicit schedule to a frozen
native suite packet. It writes a new file exclusively and rejects rebinding an
existing combined plan. The native suite accepts `--workload plan28-combined`.
An execution requires `--keep`, explicit `--approve-costs`, the existing matching
single-use ledger authorization, writer ownership and the usual release checks.
This work does not create a ledger authorization or authorize another paid run.

Seventeen existing workloads cover scoped product, cold delivery, paired Echo
and LLM comparisons, diagnostic/model recycle, four-arm capacity, admission/load,
model soak and faults. Soak and measurements precede injected faults. The binding
requires exact order, positive per-workload/setup/closeout budgets, one attempt
and no retries. Total windows must fit the native ceiling; the H100 two-hour
guard remains. Capacity controls must also fit the capacity phase itself during
preflight, rather than merely fitting the larger suite window.

Setup provisions the in-region client inside the registered job. Its binary
must be an artifact in the release manifest, and its Terraform and runner sources
must be pinned. The quota check includes its two standard vCPUs. Both raw
controls have frozen endpoints, certificates, same-project/same-GPU identities
and security groups. Their certificates reach the client together; both group
identities are recorded before network-rule changes, and explicit teardown
handles both. Combined direct comparisons cannot use the legacy single live
endpoint override. Workload deadlines restore on failure, progress is saved
after each workload, and GPU/release failures stop progression as before.

This selected topology requires **four simultaneous GPUs**: two platform
workers and two dedicated raw controls. It is a proposed freeze contract, not
an approved allocation. The two-worker platform cap is unchanged. The synthetic
test schedule's short windows do not establish a feasible real campaign schedule.

## Independent inventory

At kept-stack closeout, the suite queries the provider APIs independently of the
platform allocation ledger. It verifies the AWS caller against the frozen
account, exhausts regional run-tag discovery and native EC2 instance, volume,
snapshot, address, NAT and endpoint pages, and saves whole JSON responses with
hashes. Nebius instance/disk listing is scoped to the frozen project; a token
remaining after `--all` is an error. Explicit raw-control IDs are joined even
when their run labels differ. API errors, repeated pagination tokens, absent
collections and missing/ambiguous controls remain recorded failures. Collection
has a bounded closeout window and never deletes infrastructure.

Closeout requires the inventory receipt to match the native result and frozen
scope, and independently rehashes its raw files. Path/symlink escapes and changed
files refuse. Inventory failure preserves the kept stack and its error evidence.

**Coverage remains scoped.** Tag discovery is not proof that a resource still
exists, and does not establish absence of untagged or unsupported resource types.
Other accounts/Regions, object versions, registry contents, IAM, invoices and
Nebius networking/buckets remain outside this collector. RDS/ELB entries may be
discovered by tags but are not independently verified through their native APIs.
`full_retained_inventory_verified` remains false even for a complete search of
the implemented categories. This does not close the whole retained-resource audit.

## Verification and remaining gates

Final registered local regression run:
`/private/tmp/p28-combined-dispatch-20261201-final2`.
All 633 checks passed; one optional real CLI parser check skipped. All 197 Python
source identities matched before/after; the test process group exited and the
job settled. Ruff and diff whitespace checks passed. The companion JSON records
log, source and implementation hashes. Earlier intermediate logs remain in the
similarly named scratch directories without `-final2`.

Tests execute the native orchestration with simulated workload boundaries,
including complete progress, a failed model stopping later faults, deadline
restoration, setup/client identity handling, retained-stack inventory errors,
multiple provider pages, raw-control identities and closeout file revalidation.
They do not run those workloads against actual hosted services or GPUs.

Five campaign cases retain explicit blocked adapter rows: preflight, security,
closeout, LISTEN/NOTIFY and idle-transaction timeout. Broader assertions inside
supported cases also require their own validators. Every broad hosted verdict
remains blocked. Whole hosted coverage, remaining inventory categories, a
feasible exact workload/count/topology freeze, fresh release/client/bake pins,
exact-diff review and fresh concrete approval remain required. Pre-run pricing
is still waived; economic qualification remains separate.

Offline binding (no cloud calls):

```sh
infra/validation/.venv/bin/python infra/localstack/plan28_dispatch.py \
  --plan BASE_PLAN --draft docs/plan/28-campaign-draft-20261130.json \
  --schedule EXPLICIT_SCHEDULE --out NEW_PLAN
```

The schedule contract and synthetic example live in
`infra/localstack/tests/test_plan28_dispatch.py`. Do not use its fixture windows,
dummy pins, certificates or resource IDs as a paid freeze.
