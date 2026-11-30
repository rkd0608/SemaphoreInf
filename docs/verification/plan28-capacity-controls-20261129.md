# Plan 28 slice 4: capacity controls and offline cost/wait reporting

2026-11-29 ET. The experiment inputs, scheduler and report foundation are built and
CPU-tested. No live capacity comparison, GPU run, paid launch or default change occurred.
The accompanying [source and validation record](plan28-capacity-controls-20261129.json)
binds this result to the tested files.

## Fixed offered work

`pkg/loadtest` now accepts explicit `arrivals`, each containing integer `offset_ms`
and `duration_ms`. There must be exactly one entry per session, offsets must be
ordered and nonnegative, durations positive, and every planned session must end within
24 hours. Profiles and legacy interval/duration fields cannot also select the schedule.
The same scheduler serves WebSocket, HTTP stream and WebRTC workloads.

These are open-loop arrivals: when the generator has no slot, the result is
`generator_limited` at the original scheduled time. It never waits for a generator
slot and quietly stretches the offered workload. Cancellation retains a result for
each unstarted arrival. Existing unprofiled workloads keep their closed-loop behavior.

Reports carry the raw workload file hash and a separate canonical arrival hash.
The arrival hash is SHA-256 of the compact JSON array with `offset_ms` before
`duration_ms` in every entry. It excludes warm-floor metadata, so paired schedules
have the same arrival hash even though their workload file hashes differ.

Executed open-loop attempts record generator arrival lateness, independently of
server admission wait. Its p99 above 10 ms flags generator saturation, alongside the
existing skipped-arrival, send-lateness and CPU checks. Legacy slot waiting does not
become an arrival-lateness sample. The WebRTC reply adapter retains this evidence.
The localstack budget uses the explicit last planned end rather than stretching
the schedule to fit concurrency. Admission/setup and settlement still require budget
headroom; an offered-window duration is not a campaign runtime estimate.

## Paired controls

`infra/localstack/capacity_experiments.py plan` generates steady and burst arms with
zero and one **additional** warm-floor replica for each declared cohort. `min_warm`
is a total replica floor, not a reserved idle-spare guarantee. Both arms retain the
same `max_replicas`, image, artifact description, protocol, slot count, recycle policy,
probe, generator concurrency and offered schedule. Burst groups occur every
`burst_size * interval_ms`; their long-run mean offered rate matches the steady arm.
Finite cohorts report their actual offered window, including a final partial burst.

The input declares counts, durations, intervals, minimum wait sample count,
observation tail, GPU cap and expected cost-component inventory explicitly. The base
spec must already pin the common replica cap, sufficient for the extra floor. Its
maximum GPU requirement cannot exceed the declared cap. Direct comparison workloads
and reconnect/behavior profiles are excluded from these clean capacity cohorts.

The checked fixture uses the proposed 30/180/900-second durations, four arrivals per
cohort, floors one/two, a common two-replica cap and one slot per replica. It has zero
GPUs and an intentionally unresolvable `example.invalid` image. It emits 12 candidate
arms and 296 **offered** minutes in total. This is a validation fixture, not a paid
campaign proposal, a useful-minute result, a rate estimate or adequate tail sampling.
All generated plans have `launch_ready: false`.

Generate the credential-free fixture in a fresh directory and validate its workload
through the CLI:

```sh
umask 077
python3 infra/localstack/capacity_experiments.py plan \
  --input infra/localstack/tests/fixtures/plan28-capacity-controls.json \
  --out /tmp/sema-plan28-capacity-example
sema-app load --plan \
  --workload /tmp/sema-plan28-capacity-example/short-steady-warm0.workload.json \
  --out /tmp/sema-plan28-capacity-example/short-steady-warm0.validated.json
sema-app validate --spec /tmp/sema-plan28-capacity-example/short-steady-warm0.app.json
```

Use a CLI built from this source. The root binary is excluded from the change. The
offline `load --plan` validates and writes the exact schedule/hash without credentials
or network calls. Strict Go app/workload validation remains required for new inputs.

## Cost versus wait report

The `report` command consumes a generated `plan.json` and an explicit observation
array. Each observation identifies `arm_id` and carries `applied_spec`, `identity`,
`initial_capacity`, `load_report`, `observation_window` and `economics_records`.
The accounting records follow [the economics contract](plan28-measurements-20261129.md),
with `qualification_evidence_ref` required on sessions claiming useful intervals.
Use one resource row per executing replica allocation; shared-service costs belong
in cost components. Freeze every cost component, including zero-cost rows with their
evidence when applicable. A complete but different inventory cannot replace it.

Comparison checks include exact workload/schedule binding, unchanged paired controls,
app incarnation/artifact/placement identity, declared initial ready-idle floor,
absence of prior busy/recycling/foreign replicas, every offered attempt, durations,
scheduled offsets, generator timing, clean usage, observation-tail coverage, resource
caps, complete GPU lifecycle time and reconciled cost shares. Sequential arms cannot
have overlapping accounting windows. Estimates and invoices or different currencies
cannot silently become a comparable pair.

Each arm reports outcome counts, refusal rate over all planned arrivals, the sample
count and p50/p95/p99 of **admitted-request** waits, and a cost/wait point containing
GPU-seconds, ready-idle GPU-seconds and serving/total cost per workload-qualified useful
minute. Refusals remain separate; an admitted-wait p95 is not an all-request service
guarantee. Empty distributions and zero-useful-minute costs remain null. Missing or
unclean arms remain visible with their problems instead of disappearing from a curve.

Warm hit rate stays null. Current usage identifies replica/revision but does not itself
bind a session to its generation and the relevant ready-idle interval. The collector
must establish that join, including the request/readiness clock boundary; neither a
fast admission nor a current status snapshot proves it. Caller-supplied observation
records and CPU fixtures do not establish live behavior.

## Verification and next gate

The focused Go race gate passed in `pkg/loadtest` and `cmd/sema-app`, including all
new scheduler/CLI cases, existing workload validation, metering/cost reconciliation
and profile compatibility. The cross-language test generates all 12 Python arms,
then validates their specs and workloads through Go and checks both hashes. It uses
no server, Docker or GPU. Go vet passed for both packages.

The selected Python gate passed **55 tests** across capacity controls, economics and
load budgets. It exercises unfair controls, tampering, dropped/duplicate results,
generator saturation, identity/cost-basis differences, overlapping windows, absent
costs, unknown GPU time, zero useful minutes and client qualification references.
Ruff formatting/lint and shell syntax checks passed. These checks establish the
offline contract; they do not establish a measured cost/wait improvement.

The existing operator wrapper now includes the full loadtest race package, offline
CLI checks and Python gate, with source identity checks for those inputs. Its newly
expanded network/SQL run has not been performed here. The previous R4a199 result
remains the earlier import/retention evidence; it cannot qualify this later diff.

Next: collect generation-bound readiness and session evidence, qualify the selected
path with actual local transport/container lifecycle, then integrate the observations
and cost inventory into the combined campaign. Preserve separate setup/fault/retained
resource costs. Exact-diff review, a fresh worker bake, runtime/rate estimate and fresh
paid authorization remain required. No spare policy or service default was selected.
