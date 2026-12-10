# Plans 24–28 before and alongside Plan 31 M0

2026-12-08 ET. The user requested that unfinished older-plan work be considered for the
combined paid staging suite before continuing Plan 31 implementation. This is the bounded
build/proof order. It does not authorize a paid launch or replace the M0 workload durations.

## Build order

| Order | Work | Deliverable and paid-suite join |
| --- | --- | --- |
| 1 | Plan 26 hop timing / Plan 24 A1 evidence | Built locally in this change: M0 enables Server-Timing without a dummy direct-arm endpoint; standard JSON and Markdown reports retain hop distributions and measured/served counts. L2 cannot pass P8 from a timed subset. New freezes carry `plan31_m0: true` from the config, and M0 execution requires `--keep`. Hosted proof remains open. |
| 2 | Plan 25 D6 freeze/readback | Built locally 2026-12-08: explicit non-burstable class, main/renewal/LISTEN budget plus headroom, Terraform diagnostics and provider/per-service effective readback before load and on attached rows. [Config and evidence](../verification/plan25-d6-20261208.md). Hosted proof remains open; carry the receipts into M0/L2. |
| 3 | Plan 28 delivery/cache campaign gaps, shared with Plan 26 | Upload byte evidence is locally built 2026-12-08: the existing private cohort measures PUT payload/acknowledgements for its five upload invocations and native closeout rehashes receipts. [Evidence](../verification/plan28-upload-receipts-20261208.md). Next: explicit fresh-worker reuse of a verified placement copy on a compatible path; hosted public/private delivery, repeated useful-output timing and image/weight placement proof remain open. Reuse existing adapters in a separately bounded companion window; preserve M0. |
| 4 | Plan 27 private-worker hardening | Inspect the actual identity and destination policy, prepare the exact permission/egress diff, then obtain the existing live-change approval. Prove private serving, permitted destinations, denied egress and stale-epoch refusal. Keep approval and live evidence open until performed. |
| 5 | Plan 28 inventory and R3 evidence | Collect resources over their actual lifetimes, separate active/setup/fault/retained phases, and bind costs to successful session-minutes. Keep warm-hit eligibility and missing components explicit. Invoice reconciliation follows availability of billing records. Add bounded capacity companion windows; do not extend or shorten M0 rows silently. |

M0 remains the original pilot, R4/R5, L2, full two-hour platform soak, full model soaks,
concurrency curves and cold-start measurements on one kept stack. Companion feature proofs
need their own frozen workloads/topology and bounds. Existing workload adapters are reused;
a new master runner or second top-level pilot is unnecessary.

## Wait for the baseline or a concrete requirement

| Item from the proposed backlog | Decision |
| --- | --- |
| Plan 25 D1 `sema_admit_v1` and Plan 24 A5 admission at grant mint | Preserve the current admission path for M0. D1 requires its accepted ADR and both-mode safety/fault checks. A5 changes authority timing and is not an M0 prerequisite. Revisit using L2 evidence and Plan 31 M5's worker-owned admission direction. |
| Plan 25 D5 table tuning/retention | Capture drift, bloat and wait evidence first. Admission-table retention is distinct from Plan 28 artifact retention and must preserve usage, timing and audit consumers. The MultiXact serialization change remains conditional on observed contention and its own ADR. |
| Plan 24 B5 GPU checkpoint/restore | Use Plan 31 M3 / ADR-127's bounded go/no-go research. No general checkpoint implementation before the cold-start/recycle baseline. |
| Plan 24 B4 recycle overlap / Plan 28 R3 default tuning | Measure the existing explicit spare-floor arms and release evidence first. Defaults change only from measured cost-versus-wait results. |
| Plan 26 capacity fallback | Defer multi-type/region/provider execution until a selected-path capacity failure justifies a bounded fallback policy. It needs profile compatibility, cost bounds and capacity/refusal evidence; it is not an invisible retry. |
| Registry mirror or persistent cache beyond the supported placement path | Add only when the selected provider path needs it and its isolation, cache identity and lifecycle can be proved. Do not label existing verified artifact copies as a complete image mirror. |

## Evidence and acceptance

**2026-12-10:** the bounded `delivery-copy-reuse` companion is now implemented and simulated
locally. Its explicit CPU copy placement is separate from GPU-only M0; no default row changes.
[Controls, checks and remaining hosted proof](../verification/plan28-copy-reuse-20261210.md).

This table corrects the supplied inventory: Plan 28 D2 and part of D3/retention already have
local implementations. See [D2 and D3 status](28-deployment-recycle-economics.md#d2--one-verified-store-for-both-source-paths),
[ADR-122](../adr/0122-public-artifact-import.md),
[capacity execution](../verification/plan28-capacity-execution-20261201.md), and
[M0 preparation](31-scale-and-robustness.md#m0--measure-the-breaking-points).
Plan 27 live hardening remains open in [its plan](27-private-worker-networking.md).

Hop timing is enabled by default for **M0 benchmark stacks**. Other hosted stacks retain the
existing opt-in response headers; aggregate Prometheus timing was already always on.
Connect/TLS absence can mean connection reuse, and ingress-check absence can mean a direct
route. Missing values are not zeros. Upstream includes ingress check, and total includes other
stages; these are not additive independent hops. L2 P8 needs admission timing for every served
session at capacity; the existing P5 check also refuses an incomplete successful-session sample.
Neither check proves timing for requests that never became successful sessions.

The implementation's local verification is recorded in the
[timing receipt](../verification/pre-m0-timing-20261208.md). Hosted timings, database behavior,
GPU/cache results, live permissions and cost claims remain unproved until the corresponding
approved campaign runs. Keep the [paid-run backlog](../context/PAID_RUN_BACKLOG.md) current.
