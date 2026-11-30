# Plan 28 measurement foundations, 2026-11-29 ET

Local implementation and verification for Plan 28's first slice. Deployment speed, GPU cleanup
latency and actual infrastructure cost remain to be measured in the combined paid campaign.

## Deployment reports

`sema-app deploy` now writes a private timing report under
`.sema/deployments/<attempt>.json`. `--report PATH` selects a path for a harness. The report
contains the attempt, organization, app incarnation, revision, spec and artifact identities,
UTC start time, monotonic elapsed times, stage outcomes and readiness time.

The stages cover validation, registry credential issuance, image preparation, upload, API
deployment and waiting for readiness. The real image path splits build and publish beneath
image preparation. Parent phases contain their children, so summing both would double-count
time. Checkpoints preserve incomplete stages. Reports contain timing outcomes and identifiers,
with request payloads, credential values and free-form error messages excluded.

`infra/localstack/deploy_measure.py` runs a deploy and a fixture-owned probe on one client host
under one monotonic clock. The probe reports whether it observed useful output and the elapsed
time of that first output. A ready CLI result followed by a failed probe remains a failed
useful-output observation.

The command accepts `--input PATH --output PATH`. The input supplies argument arrays
`deploy_argv` and `probe_argv`, plus finite positive `deploy_timeout_s` and
`probe_timeout_s`. The wrapper appends the CLI's `--report` argument. The probe writes a
JSON object containing `useful` and `first_useful_seconds`. Command arguments and process
output stay out of the observation. Its output includes a reference to the sibling CLI report.
The combined campaign still needs its exact fixture probes and preparation-phase joins.

## Release evidence

- Shared `appcontrol.ReleaseEvidence` contains the device residue map and baseline-wait
  counters. The agent clears previous evidence before a new recycle and reports the current
  attempt on success or failure once a device check has occurred.
- The agent reports before the ready/failed transition. Its request names the worker epoch,
  replica and outgoing generation. The directory verifies ownership and the recycling state.
  An identical retry is idempotent. A changed replay or different generation refuses.
- Migration 0078 adds structured evidence to the replica timeline and uniqueness per
  replica/epoch/generation. The standard migration command includes it.
- `ReplicaStart.release_evidence` carries the data through worker status and the starts API.
  The benchmark export retains raw recycle attempts, outcomes and evidence coverage alongside
  its distributions. Missing evidence stays missing, and failed/incomplete starts remain visible.

The Docker fixture exercised a CPU container's accepted release through a compiled link-mode
worker, the HTTP API, PostgreSQL and the status read. Synthetic PostgreSQL reports exercised
GPU residue/counter values. Actual GPU sampler cost and residue still require hardware evidence.

## Economics records

`infra/localstack/economics.py --input PATH --output PATH` consumes explicit accounting records.
Its input declares the observation window, currency, workload identities, cost allocation rule,
expected cost-component inventory, costs, resource intervals and client-observed sessions.

Each cost component supplies a unique ID, interval, amount in currency micro-units, currency,
estimate/invoice basis, serving/test scope, evidence reference and workload shares. Rounding
residue and unassigned cost remain explicit. The campaign ratio includes unallocated costs.
Missing expected cost components keep the inventory incomplete.

Each resource supplies a unique identity, workload, provisioned interval, GPU count and known
startup/ready-idle/recycle/release intervals. Connected session intervals determine serving time
by union on each resource, preserving single counting for concurrent sessions. Uncovered time
is unknown. Overlapping lifecycle phases and serving during cleanup refuse.

Each session supplies its unique ID, workload, connected intervals and successful intervals.
Successful time must lie within connected time. Refused attempts can have empty intervals and
no assigned resource. The report preserves offered, connected and useful counts, useful minutes,
GPU time by state, warm waste, recycle GPU-seconds per connected session, and cost per successful
minute. A zero successful-minute denominator produces an undefined ratio with its costs retained.

The accounting engine is executable locally. Automatic provider/service cost inventory collection,
fixture-specific useful-interval production and invoice reconciliation remain campaign work.
No provider price, bill or production savings is established by these tests.

## Verification

| Check | Result |
| --- | --- |
| Full PostgreSQL-backed Go run across pkg and cmd | 32 package passes and 9 packages without tests. The cmd package's sole failure was the missing migration-list entry, corrected afterward. |
| Focused PostgreSQL race checks after that correction | Agent baseline, directory start/release timeline, CLI trace and default migration-list checks passed. |
| Compiled Docker prepared fleet in link mode | Passed rollout, sessions, recycle, drain and persisted release-evidence assertion. |
| Installed CLI quickstart plus deploy/trace checks | Passed with real API, PostgreSQL and registry, and the existing stand-in worker. The CLI report records completed build/publish/deploy/wait stages and readiness. |
| Python localstack suite | 234 passed before the last refused-demand regression was added. |
| Final affected Python files | 24 passed, including refused demand, costs without useful minutes, concurrent sessions, allocation gaps, failed probes and timeouts. |
| Ruff on the new modules/tests and benchmark collector | Passed. |
| Formatting and diff checks | gofmt and git diff --check passed. |

The initial sandboxed Python run could not bind loopback sockets. The rerun with local socket
access passed. Temporary services stopped and the Docker test inventory was empty after cleanup.
The user subsequently authorized commit and push. Engineering commit fde52ec is on main and
the checkpoint branch.
