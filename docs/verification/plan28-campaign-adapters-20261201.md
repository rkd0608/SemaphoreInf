# Plan 28 campaign execution and model receipts

2026-12-01 ET. The local campaign command now runs product/security,
prepared-worker and admission/load slices sequentially, saving a combined
report after each slice. Each slice keeps its native receipt and scoped
verdicts. Independent slices can continue after an assertion fails and its
resources are verified clean. Unresolved resource ownership stops execution.

The native model receipt adapter reads the existing HTTP LLM timing and
recycle artifacts. It requires an original exact-plan suite receipt and
verified workload release. It recomputes matched first-token timing, checks
the fixed 128-token completion length, and requires at least 100 measured
pairs after warm-up. Recycle qualification requires 30 samples, distinct
generations, complete phase timing, accepted GPU release and per-device
residue. Missing samples and incomplete usage remain errors.

These joins retain scoped model evidence in the Plan 28 report. The full
hosted verdict still requires the remaining campaign assertions and exact
hosted release.

## User decision

The user waived pre-run pricing and cost estimates on 2026-12-01. They are
no longer launch prerequisites. Missing prices keep useful-minute cost
qualification open. Workload and resource bounds, exact release provenance,
ownership and explicit paid-run authorization remain required.

## Rehearsal findings

The first combined local run used a long nested results directory. PostgreSQL
could not start because its Unix socket path exceeded macOS's 103-byte limit.
All three slice registrations settled after their cleanup checks. The wrapper
now uses a dynamically allocated numeric-loopback TCP port in every mode,
matching the prepared fixture's existing transport.

The next run passed the product API, archive and security checks. The CLI
quickstart completed its customer commands, then its final assertion failed
with `conn busy`. The simulated worker and final assertion shared a single
inspection connection. The fixture now uses a dedicated worker connection,
cancels and joins that goroutine before closing it. The corrected product
slice passed with matching source hashes and verified cleanup in
`/private/tmp/p28-product-fixed-20261201/campaign-report.json` (native
`sema-public-import-verification.t9pZ6r`).

The prepared-worker and admission/load slices passed in the second combined
run, with matching sources, verified cleanup and settled jobs. Their native
directories end in `HeUHig` and `EokX6X`. The combined report correctly retains
the earlier product failure. These results are separate source snapshots;
they do not prove a full combined run at the final source revision.

Initial socket-path failure report:
`/private/tmp/p28-combined-local-20261201-a/campaign-report.json`.

Current combined rehearsal:
`/private/tmp/p28-combined-local-20261201-b`.

The recycle collector now polls during load and merges generation starts
across the API's four-start reporting window. A stable start identity also
replaces an in-progress snapshot when the generation advances. This retains
the 30 required recycle observations without changing API retention limits.

The registered `bench-llm-soak` workload requests 723 complete 128-token
responses at five-second intervals, with four-second per-request limits.
It requires at least one hour between first and last useful output, no
request-output gap above ten seconds, successful first attempts, boundary
resource/backlog observations, and a separately settled reuse probe. This
is cadenced model service over an hour. It does not exercise a single
persistent connection for an hour. Receipt tests reject missing resource
metrics and reuse probe identity/digest mismatches. These are local synthetic
checks; actual GPU soak qualification remains open.

Whole-campaign hosted dispatch, capacity execution and complete closeout
remain open. The approved Q-009 inventory and two applied hardening changes
are recorded in [the inventory evidence](plan28-q009-inventory-20261201.md).

Final verification at this working source passed all 461 localstack Python
tests, Ruff checks and formatting for the seven changed Python files,
`bash -n` for the PostgreSQL wrapper and `git diff --check`. The offline test
job exited successfully and settled. Raw test log:
`/private/tmp/p28-q009-20261201/tests.log`.
