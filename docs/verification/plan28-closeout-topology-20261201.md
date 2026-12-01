# Plan 28 closeout and explicit capacity topology

2026-12-01 ET. Local implementation and simulated verification only. No
provider mutation, paid allocation or new launch approval occurred in this slice.

The campaign reporter accepts `--closeout-result`, `--closeout-plan` and
`--closeout-work`. It requires an original exact-plan suite receipt and saves
each selected workload's native status, missing-load findings, raw file hashes,
session counts and usage-reconciliation result. Missing selected workloads
remain visible. It checks executed workload digests, offered attempt inventory,
unique session identities across reports, settled usage and workload release.
Symlinks cannot make it read artifacts outside the supplied run directory.

The reporter leaves retained provider inventory, retained cost projection,
estimated costs and later invoices explicitly incomplete. It does not advance
the broad hosted campaign verdict. Replaying the original failed Phase 2b
directory-mode receipt preserved `bench-llm: failed`, `bench-recycle: missing`
and `bench-llm-recycle: missing`, with unreconciled usage. This replay does not
supersede later successful resumed Phase 2b measurements. Replay output is
`/private/tmp/p28-q009-20261201/historical-closeout.json`.

Capacity reports now distinguish waiting comparisons from economic comparisons.
Missing price/cost records can leave otherwise complete waiting evidence usable.
App incarnation, artifact, placement, schedule, usage, initial floor, source
controls, observation windows and clock/readiness checks still apply. Missing
prices keep economic comparisons incomplete. Full continuous warm-hit eligibility
remains unknown; no capacity default changes follow from these reports.

The staging topology resolver accepts an explicit `--nebius-gpu-count 2` for
two single-GPU workers. Existing defaults remain one. The provider profile cap
must match this count during freeze and validation. A one-worker profile paired
with a two-worker freeze is rejected before cloud reads. AWS GPU quota accounting
remains zero for these Nebius workers; their AWS CPU control plane is unchanged.
The provider catalog permits caps one or two while requiring one GPU per worker.
The H100 suite's two-hour guard remains unchanged. A full combined campaign
schedule must fit approved windows rather than silently extending this bound.

Verification passed 545 Python checks with one skipped optional real CLI parser
check (`SEMA_TEST_CLI` was unset). The run covered all localstack tests plus the
R7 capacity, staging packet, Nebius adapter and generated GPU catalog tests.
Ruff and formatting checks passed for changed files and `git diff --check`
passed. The registered local test job exited and settled. The final log is
`/private/tmp/p28-q009-20261201/topology-tests.log`.

The next bounded implementation is actual capacity-arm execution, preserving
one app incarnation across paired floors, confirmed empty prior fleets, exact
executed controls and before/after clock samples. The combined hosted dispatcher,
independent retained-resource inventory, final source delta, worker bake and
reviewed frozen schedule remain open. This result does not mark Plan 28 complete.

The existing lifecycle provides a concrete path for the capacity executor:
suspend and verify release, stage the next frozen spec while suspended, resume,
promote after candidate readiness, then attest the exact ready-idle floor before
offering arrivals. `pkg/directory/appdir/traffic_test.go` already exercises staging
while suspended and refusal to promote until resume. Promotion checks one ready
candidate in `deployments.go`; it does not attest the whole warm floor. The new
executor must collect that separate floor snapshot. This source inspection is
not an executed paired-capacity rehearsal.
