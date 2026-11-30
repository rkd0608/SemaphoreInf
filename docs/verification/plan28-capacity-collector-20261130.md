# Plan 28 capacity collector: local implementation and remaining rehearsal

**Later operator gate, 2026-11-30 ET: passed.** Run
`/tmp/sema-public-import-verification.ojvtVk` exited 0. The actual PostgreSQL collector
test passed, as did 98 selected Go test/subtest cases, 56 loadtest cases and 89 Python
checks. The only loadtest skip required an optional external echo endpoint. All 579
source identities matched the current checkout at review. PostgreSQL stopped and the
registered job settled. Log hashes are retained in the companion JSON. This supersedes
the earlier SQL-skip status below; actual Docker worker/lifecycle collection remains open.

2026-11-30 ET. Implemented the read-only collector and the admission-generation/readiness
join described by [ADR-123](../adr/0123-capacity-observation-boundary.md). No cloud/GPU
resource, paid workload or service-default change occurred. This extends the earlier
[offline controls](plan28-capacity-controls-20261129.md); their dated source hashes remain
historical, while [this source/test record](plan28-capacity-collector-20261130.json)
records the current collector diff.

## Collected evidence

The operator-only `capacity-evidence` endpoint reads a single repeatable-read PostgreSQL
snapshot. Admission pins come from `app_sessions`: revision, replica, allocation and
generation, plus admission/connection/settlement timestamps. The current replica's
generation cannot overwrite them. The raw readiness timeline retains earlier worker
epochs, unlike the existing current-epoch worker-start presentation.

The response also includes the current app incarnation, active revision and native spec
digest, a database-clock observation timestamp and current replica/slot/lease state.
Sessions overlap the requested window; timeline history for those incarnation-scoped
replicas is retained up to the response bound. Limits are 24 hours, 1,000 sessions,
256 replicas and 10,000 events, with a five-second store deadline. Overflow explicitly
marks the response truncated. A changed incarnation/revision or incomplete response
cannot qualify a join. The endpoint reads identifiers and lifecycle codes, with no
payload, command, environment, release blob, provider error text or credentials.

The capture client in `infra/localstack/capacity_observations.py` reads an existing app
through HTTPS or numeric-loopback HTTP. It refuses redirects and inherited proxies,
uses a ten-second HTTP deadline, caps replies at 8 MiB, and checks fixed response fields.
The admin token is process-only (`SEMA_APP_ADMIN_TOKEN`); output contains neither it
nor arbitrary API error bodies. Records use exclusive creation and mode 0600, including
under the operator's previously observed unusual umask.

Each sample brackets the database observation timestamp with client send/receive wall
times and monotonic elapsed time. No sampler deploys an app, allocates capacity, changes
a warm floor, stops a worker or deletes infrastructure.

## Clock and lineage join

The join requires explicit, frozen `max_drift_ppm`, `max_distance_ms` and
`max_wall_error_ms`. There are no inferred uncertainty defaults. Nearby before-and-after
sample brackets bound the request's database time. Each bound is widened by the declared
clock drift and intersected with the others. Disagreement, client clock steps, missing
brackets and overlaps at the readiness boundary produce unknown results.

For each admitted client session, the join requires its immutable admission pin, a settled
record and matching allocation/revision lineage. It looks for the matching generation's
gateway-admittable transition and preceding ready state, preserving epoch information.
Missing history, generation invalidation, reversed event times or multiple possible worker
epochs remain unknown. Current generation 2 can therefore retain a valid generation-1
session result; a reused generation number across ambiguous epochs cannot silently match.
Client admission-response time, when present, must also permit the database admission time.

The joined output distinguishes `ready_before_request`, `ready_after_request` and unknown
results. `ready_before_request_rate` is over admitted samples and becomes null when any
is unknown. It is conditional on the declared clock drift bound, not clock certification.

The full `warm_hit_rate` remains null. A generation's recorded admittable transition does
not prove that a slot and live lease remained eligible throughout the request boundary.
This narrower readiness result must not be relabeled as complete warm availability.
Nonadmitted refusals retain the independent offered-request denominator in the capacity
comparison. No fast-response threshold is used to infer readiness.

## Binding the controls and report

The offline CLI now supports binding both workload and app spec:

```sh
sema-app load --plan --workload ARM.workload.json --spec ARM.app.json --out ARM.validated.json
```

It strictly validates both inputs, checks app/transport/warm-floor agreement and offered
lengths, then records the raw workload hash, canonical arrival hash, raw spec-file hash
and native defaulted-spec digest. No credentials or network are needed for this mode.
The root binary is excluded from the diff; use a CLI built from the current source.

For collected comparisons, add these fields to each existing arm observation:

- `controls_validation`: the corresponding offline CLI output.
- `capacity_samples`: the credential-free capture records, including before and after load.
- `clock_policy`: the same explicit policy frozen in the plan controls.

The comparison checks the CLI digest binding and rejects absent or changed clock policy.
It joins generation readiness automatically. Its initial warm-floor check derives from
the actual nearby pre-load snapshot, requiring ready state, zero held slots, a live lease
and gateway readiness at the expected revision. It records snapshot age and identity;
a manual `initial_capacity` claim cannot override collected evidence.

The standalone `join` command takes a JSON object containing `load_report`, `samples`,
`scope` and `clock_policy`; scope includes `organization`, `app`, `app_id`, `revision_id`
and the native `spec_sha256`. It writes the same reviewable join without credentials.
Cost/usage/quality records remain separate requirements. This collector does not discover
prices or certify that the campaign inventory includes every shared-service cost.

## Local verification

- Focused Go race checks passed across directory, API, loadtest and CLI: 33 test/subtest
  cases passed. The API tests use in-process HTTP recorders and verify operator-only
  authorization, bounded windows, no-store responses, scope isolation and explicit
  truncation. The offline cross-language gate validates all 12 control arms and both
  raw/native spec digests. Go vet passed for all four packages.
- **89 Python checks passed** across collector, capacity controls, accounting and load
  budgets. They cover clock uncertainty, cold/warm-boundary classification, generation
  recycling, epoch ambiguity, missing/truncated history, invalidation, private file modes,
  credential-free capture, safe transport errors, CLI output and comparison integration.
- Ruff formatting/lint, shell syntax and diff whitespace checks passed.

The PostgreSQL-backed case
`TestPgCapacityEvidenceKeepsAdmissionPinsAndHistoricalEpochs` compiled but **skipped**
because this environment has no usable test PostgreSQL connection. It exercises actual
read-only SQL, tenant/incarnation scope, old generation/epoch preservation and timeline
overflow. It has not passed here. Native PostgreSQL IPC, TCP listeners and Docker access
remain restricted; unit fixtures do not establish their behavior.

## Next executable gate

The operator wrapper now includes that PostgreSQL case, collector API/CLI regressions,
the full loadtest transport race package and the selected Python checks. It registers
itself, checks source identities and stops its private test PostgreSQL before settlement.
It starts no model, container or cloud resource. Run from a normal terminal:

```sh
cd /Users/rakshitdwivedi/SemaphoreInf
SEMA_VERIFY_GO_CACHE=/tmp/sema-public-import-verification.k87x54/go-cache \
  bash tools/verify_public_import_jobs.sh
```

Keep the returned `Results:` directory. This is the next SQL/transport gate, not a complete
Docker lifecycle or combined campaign rehearsal. The older R4a199 result predates this
collector and cannot qualify it. After this gate, exercise the collector against the
actual CPU prepared-worker/gateway lifecycle, then finish campaign observation/cost
collection, exact-diff review, fresh worker bake and the costed paid freeze. Full warm-hit
eligibility evidence remains an explicit gap. No paid authorization is renewed.
