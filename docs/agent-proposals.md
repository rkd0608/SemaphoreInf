# Agent proposals

Agents append proposals here. They never add directly to
[the queue](agent-queue.md).

Each proposal is a candidate slice, not an approved task. The user decides whether to move
it into the queue.

Format:

```md
## YYYY-MM-DD — <title>

- why now: <observed failure or qualification gate>
- acceptance: <executable check or exact artifact>
- scope: <expected paths>
- risk: low | medium | high
- approval: none | human | paid-run
- effort: <hours or days>
- status: proposed | accepted | rejected
```

Rules:

- Prefer work that closes an observed selected-path failure or an accepted qualification
  gate.
- No proposal without an observable failure, a qualification requirement or a named risk.
- Do not duplicate an item already in the queue.
- Keep proposals short. The acceptance is the important part.

---

## 2026-11-22 — Make the real Nebius store accept the placement copy

- why now: R6 `run-r6c` failed every MC workload with `placement nebius-cpu artifact copy:
  placement store did not accept the copy`. Local MC-05 passes on MinIO, so the gap is in
  the real Nebius object-store/registry path. A forced-Nebius run will hit it first.
- acceptance: A written diagnosis names the exact bucket, policy or credential condition
  and the failing API response, using read-only evidence and a local test that reproduces
  the failure class. No write and no paid run.
- scope: `pkg/appartifact/**`, `pkg/directory/appdir/**`, `infra/validation/staging_nebius.py`,
  `docs/verification/**`
- risk: high
- approval: human (read-only cloud)
- effort: half a day
- status: proposed

## 2026-11-22 — CM-09 beyond 1000 sessions

- why now: R4 CM-09 failed on the 1000-session usage-export cap (HTTP 422), not on the
  platform invariants.
- acceptance: A local CM-09 run with more than 1000 sessions reconciles usage exactly, or
  the export paginates/aggregates without the cap. The 422 behavior is removed with a
  bounded alternative or named as a harness limit with evidence.
- scope: `pkg/directory/appdir/usage_report.go`, `infra/localstack/workloads.py`, tests
- risk: medium
- approval: none
- effort: half a day
- status: proposed

## 2026-11-22 — Judge the 2 h PL-12 soak

- why now: R5 timed out at 3600 s against a 2 h / 7,200-session workload; the load-budget
  fix landed but the soak has not been judged.
- acceptance: An approved local soak runs the full profile with the corrected budget and
  timeout, and its pass/fail is recorded with the exact workload shape. The suite refuses an
  unservable profile before starting.
- scope: `infra/localstack/stack.py`, `workloads.py`, `resilience.py`, tests
- risk: low
- approval: none (long local run; register it first)
- effort: one run plus a short report
- status: proposed

## 2026-11-22 — Make the slow-reader fault force a cut-off

- why now: RS-08 passed without ever forcing the cut-off; the flood was too small locally and
  on staging, so the check proves less than its name says.
- acceptance: A local fault-injection test drives the reader past the bounded buffer and
  observes the cut-off, the release and the exact-once settlement. The check fails if the
  cut-off does not happen.
- scope: `infra/localstack/resilience.py`, `resilience_faults.py`, tests
- risk: medium
- approval: none
- effort: half a day
- status: proposed

## 2026-11-22 — Warm-vs-cold start and a non-generator-limited concurrency run

- why now: R3 cold start is 48.5 s with 43.4 s in enrollment and R4 was partly limited by
  the 8 vCPU / t2.small generator, so the saturation curve is not measured.
- acceptance: Two staged runs with the same frozen packet report cold and warm start by
  phase and a concurrency sweep whose last point is generator-independent (CPU headroom
  above a stated threshold). No paid run without approval.
- scope: `infra/validation/staging_capacity.py`, `docs/verification/**`
- risk: medium
- approval: paid-run
- effort: one day plus run time
- status: proposed

## 2026-11-22 — AWS GPU half of R7, after the quota grant

- why now: AWS us-east-1 G/VT quota is 0; request a524dafc… is CASE_OPENED. The Nebius L40S
  path is the first half of R7.
- acceptance: After the quota grant, a distinct AWS GPU image is baked and qualified with
  the same GPU-01..04 judgments and exact device evidence, without weakening the Nebius
  gate.
- scope: `infra/terraform/**`, `infra/worker-ami/gpu/**`, `docs/verification/**`
- risk: high
- approval: paid-run
- effort: multi-day
- status: proposed

## 2026-11-23 — Count and log the warm-start no-capacity refusal (the silent path behind R7 starvation)

- why now: R7 `s5-20261123-1556-a3bc` gpu-echo starved with `replicas: []`, `allocations: []`,
  `recent_failures: []` and empty controller journals for "cannot be placed" / "placement refused
  a worker" / "placement artifact copy". The one path that produces exactly that evidence shape is
  `pkg/directory/appdir/fleet.go:219-223`: on `ErrNoCapacity` for a non-surge (warm) start the
  scaler returns silently — no log, no `ScaleReport` counter, no placement block (only
  `start.surge` bumps `report.SurgeRefused`). The scaler's own logging (`scaler.go:159-164`) and
  `observeScale` (`controller_metrics.go:191-201`) never see it. This is the highest-probability
  root cause and closes both user concerns (diagnose-beforehand, production debuggability).
- acceptance: A Go regression test (mirroring `fleet_test.go` / `scaler_prepared_test.go`) drives
  `ScaleOnce` with a warm start whose eligible placement returns `ErrNoCapacity` and asserts
  (1) the returned `ScaleReport` has a nonzero new counter (e.g. `CapacityRefused`),
  (2) `observeScale` exports it as a `scale_decisions` label, and (3) a `scale pass` log line
  names placement, app and revision. Test fails before the change (field absent/zero), passes
  after. Gates green: `go build ./...`, `go vet ./...`, `go test -race -count=1 ./...`.
- scope: `pkg/directory/appdir/fleet.go`, `pkg/directory/appdir/scaler.go`,
  `pkg/directory/appdir/controller_metrics.go`, `pkg/directory/appdir/fleet_test.go`
- risk: low (additive counter + log; no placement-decision change)
- approval: none
- effort: half a day
- status: proposed

## 2026-11-23 — Pre-workload Nebius enrollment gate with worker-side evidence capture on starvation

- why now: `staging_boot.py` `role_startup` proves only AWS roles booted; nothing waits for the
  Nebius GPU worker to enroll and offer a slot before gpu-echo's 600 s `wait_slots` clock starts.
  A dead Nebius worker costs ~10 paid minutes and ends in an undiagnosable timeout because
  teardown deletes the instance before any Nebius state (instance list, serial console, bootstrap
  status) is captured — `enrollments.json` (`staging_target.py:131`) tracks only AWS worker
  children via the allocation ledger, and a worker that never enrolls produces no ledger row.
- acceptance: A pytest regression (mirroring `infra/localstack/tests/test_staging_target.py`)
  drives a simulated run whose required placement never offers an enrolled slot and asserts it
  (1) raises a typed pre-workload failure naming the placement and the wait allowance BEFORE any
  workload/load starts, and (2) writes worker-side evidence (Nebius compute instance list with
  state, worker group, any serial console) into the run directory before teardown. A run whose
  worker enrolls proceeds through the gate. The local pytest suite stays green.
- scope: `infra/localstack/staging_target.py`, `infra/localstack/staging_suite.py`,
  `infra/localstack/tests/test_staging_target.py`, possibly a read-only describe helper in
  `infra/validation/staging_nebius.py`
- risk: medium (suite flow + evidence ordering; reuses the existing `cleanup_run` list
  capability, no new cloud-write calls)
- approval: none
- effort: one day
- status: implemented 2026-11-23 (design corrected in review: capture after a failed
  GPU run, before teardown — a pre-workload gate is impossible because the controller
  launches the worker VM only on the first deploy; see
  docs/verification/r7-worker-evidence-capture-20261123.md)

## 2026-11-23 — Local simulated gpu-echo starvation that self-diagnoses via the new no-capacity signal

- why now: the user wants failures found before $20 runs. A local/simulated reproduction of the
  exact R7 shape — spec `placement.providers=["nebius"]`, `scaling.min_warm=1`, controller never
  offers a slot → readiness stuck at `available_slots: 0` — costs $0 and turns the R7 failure
  into a repeatable, non-paid gate. It depends on the first proposal: today this scenario
  produces three empty arrays; with the counter it self-diagnoses.
- acceptance: A local simulated test (mirroring `infra/localstack/tests/test_gpu_workers.py` and
  the localstack run flow) builds a `gpu-echo` spec with `placement=["nebius"]`, `warm=1` against
  a stub placement that never offers a slot, and asserts the run reaches the refuse path with
  controller evidence that includes the no-capacity signal from the first proposal. Evidence
  labelled `simulated`. Local pytest green.
- scope: `infra/localstack/tests/test_gpu_workers.py` (or a new fixture/test), possibly a small
  stub in `infra/localstack/gpu_workers.py` / `workloads.py`
- risk: low
- approval: none
- effort: half a day
- status: proposed

Ranking: 1 → 2 → 3 (3 depends on 1). Proposer caveats retained: it did not confirm
`ErrNoCapacity` is the only silent abort path on the provider-create side, and the counter is a
signal, not the worker-enrollment root-cause fix.

## 2026-11-24 — Operation-aware absence: never abort an in-flight create (R7 retry7 root cause)

- why now: R7 retry7 (`s5-20261124-0128-9000`, see
  docs/verification/r7-retry7-aborted-create-20261124.md) proved the controller aborts its own
  in-flight worker create: the launcher is fire-and-forget and discards the operation id, the
  reconciler's absence judgment is anchored to a 30s row-age grace (not create issuance), and
  Nebius's read surface (list / get-by-name / get-by-id) returns not-found while the create
  operation is pending (~104s measured for one L40S). The controller recorded
  exited_before_ready 0.44s after initiating create and its delete aborted the create
  (OperationAborted, aborted by its own delete op). Production impact: every Nebius L40S cold
  start races this; the dead-start machine (maxDeadStarts=3) then HALTs the revision —
  customer-facing outage mode plus billed create/delete churn. Consulted with the proposer
  subagent (2026-11-24); its ranking and caveats retained below.
- proposals (proposer-ranked):
  1. Operation-aware, issuance-anchored absence — persist `create_issued_at` and
     `create_operation` on the allocation row (new migration), add optional provider capability
     `CreateObserver` (Nebius via the operation service), and rewrite the absence branches in
     `resolveIntent`/`observeRunning` to three-way semantics: pending op => uncertain; concluded
     => adopt or absent; no op capability => per-provider create-window fallback. Restores the
     invariant "a controller with an unresolved create in flight never issues a negative
     existence judgment or a delete for that resource". approval: human (new migration +
     core reconcile change). effort: 2-3 days.
  2. Regression gate first (free): a lagging-listing fake provider proves an intent/unknown
     row older than AbsentGrace with an in-flight create is never marked absent/terminated and
     never deleted, and is adopted once the listing catches up. Fails today, passes after (1);
     also pins the exact firing branch (resolveIntent vs observeRunning) that the torn-down
     controller log left unproven. approval: none. effort: half a day.
  3. Release-side guard + create-call budget: refuse/retry a Terminate while the row's create
     op is pending ("never abort your own in-flight create"), and give the create call a
     deadline >= max create duration (today CallTimeout=60s < the 104s op). Defense in depth
     independent of (1)'s correctness. approval: human (release path). effort: 1 day.
- proposer caveats retained: the exact R7 firing branch is unproven until (2) lands; the Nebius
  SDK operation-service surface must be confirmed during (1); spot queues longer than any
  window need the op API for definitive state; (1) changes the core reconcile branch and needs
  the (2) test landed first plus full /verify and /review. No paid run is involved in any of
  the three.
- status: proposed

## 2026-11-24 — Systemic robustness programs (audit: platform-robustness-audit-20261124.md)

Three programs from the robustness audit (two explorers + proposer, OpenCode Go models;
user asked for structural gaps, not one-off fixes). Ranked:

- **A. Real-infrastructure qualification ladder** — read-only preflight (IAM shape, image
  quota headroom, control_url reachability) + a bounded real worker canary (<= $0.10 target,
  ~$0.07 observed) exercising create -> reconcile -> enroll -> heartbeat through the actual
  controller path, plus a pre-release customer journey gate. Machine-readable seam-probe.json;
  missing observations fail closed. Catches today's failures #1-#4. approval: paid-run
  (probe runs). effort: 4-6 days.
- **B. Worker boot/enrollment diagnosability by construction** — bounded retry for transient
  enrollment failures with distinct terminal auth errors; redacted structured boot-stage
  journal (agent verify, DNS, TLS, claim, challenge, join, heartbeat) via a verified
  provider-readable evidence path (serial console through SDK or scoped expiring diagnostic
  upload) with matching controller-side refusal ids; never log credentials. Makes the
  never_ready class explainable. approval: human. effort: 3-5 days.
- **C. Generated self-validating run bundles** — generalize reprepare.sh: one generator for
  basis/pins/work dirs/watcher rules/keep semantics; --check verifies ledger basis, files,
  work-dir ownership and watcher receipts before any cloud call; all outcome states
  (including partial) tested. approval: human. effort: 2-3 days.

Phasing: complete the pending kept-environment enrollment diagnosis first (its evidence
defines the canary and Program B's evidence path); do not interrupt it for tooling
refactoring. status: proposed

## 2026-11-24 — R7 path decision: Modal pre-run rejected; smoke-first Nebius window

Consulted with the proposer (2026-11-24) on the user's question "run R7 through Modal first
to catch bugs preemptively, then a final Nebius run?". Verified: no Modal provider exists in
pkg/; the four real R7 failure classes (L40S capacity refusal, IAM PermissionDenied,
controller aborting an in-flight create on listing lag, cloud-init /run noexec) are all
Nebius-seam properties Modal cannot exercise (containers, no cloud-init, different scheduler
and IAM, different create/reconcile surface); provider-agnostic logic is already qualified
free by the localstack suite (90 passed/1 skipped focused, HTTP streaming 6/6, steady 30/30).
Proposer-ranked proposals:

1. **Qualify the noexec fix with a bounded real-Nebius H100 GPU Echo smoke** — single
   $30 window ($10 forced re-bake: pin discipline binds the bake receipt's agent_sha256 to
   the new sema-linux digest; + $20 suite), led by the first-cycle GPU Echo gate
   (create → bootstrap → enroll → ready → one public echo) before any other workload.
   Acceptance: enrolled worker + one echo round trip, or a decisive serial-console boot
   milestone. approval: paid-run, user launches. effort: prep ~1h offline + one run.
2. **Refreshed read-only H100 pre-launch probe** — fail-closed seam-probe verdict (image
   quota headroom, gpu-h100-sxm on-demand advice, project VM/GPU quota, control_url) folded
   into the launch sequence right before the user's click, so capacity refusal cannot sink
   the single-attempt window. approval: human (read-only cloud). effort: <1h.
3. **ADR: reject the Modal-first detour for R7** — one-page record with the seam→Modal
   mapping table and the defer-until-demonstrated-need rule, so the question is decided once
   and not re-litigated per session. approval: human (docs/adr/**). effort: half a day.

status: proposed

## 2026-11-25 — Performance benchmark program; step 0 probe packet ready

- why now: Every recorded latency number is polluted by the operator-Mac (US-East) → AWS
  us-east-1 → Nebius eu-north1 path; zero measurements touch GPU compute (echo never uses
  the GPU, Speaches served 0 chunks on the `turn_detection:null` fixture rejection, the LLM
  hit `startup_timeout` at the 600 s budget during a ~22 min pull); n=3/n=1 samples. The
  moat claim (orchestration overhead over a raw same-GPU container) has no numbers.
- acceptance: Step 0 packet `dist/bench-probe-20261125/` validates offline
  (`run_probe.py --plan probe-plan.json` → `{"valid": true}`) and, once operator-launched,
  produces `work-*/result.json` with (a) an operator-identity CPU create (`cpu-d3/2vcpu-8gb`)
  in the GPU project eu-north1 — the untested create path, (b) TCP-connect RTT from inside
  eu-north1 to AWS us-east-1 vs AWS eu-north-1 (Stockholm) — the geography that decides the
  Phase 1 gateway topology, and (c) teardown verified empty. Exit 0 only on pass + verified
  empty. Fixed after reviewer round 1: authorize no longer pre-consumes the claim, cleanup
  sweeps by run label with rules-before-group deletion (bake pattern), registration retires
  only on verified-empty, the active-resource guard reads the state doc, and the wrapper
  pins the plan digest.
- scope: `dist/bench-probe-20261125/` (frozen plan `bfef135c…`, runner `4120f32e…`, operator
  wrapper), `docs/agent-proposals.md`, `docs/context/CONTINUATION_STATE.json`. Later phases
  (direct-vs-proxied latency, model-bake TTFT, saturation/economics) are separate slices;
  the full program plan is recorded outside the repo with the operator.
- risk: medium (new paid packet; no GPU window; no controller-SA IAM dependency — the probe
  VM is operator-identity benchmark infrastructure, never enrolled)
- approval: paid-run (operator launches `sh launch-probe.sh --run`; 2026-11-25 the user
  removed the cumulative ledger-allowance barrier — per-run explicit approval remains the
  only cost gate)
- effort: prep done (offline-validated); run ≈ 15–25 minutes
- status: proposed

## 2026-11-25 — Bench freeze launcher for the Phase 1 direct-vs-proxied echo run

- why now: The plan-23 benchmark collector and direct-vs-proxied comparator are landed
  (`infra/localstack/benchmark.py` + tests). The next step is the freeze that turns them
  into an executable campaign: `r8_launch.py --freeze` refuses with "a frozen R8 packet
  already exists" because R8 is single-use and consumed, so the benchmark needs its own
  campaign.
- acceptance: A new `bench_launch.py` (modeled on `r8_launch.py`) exposes
  `--freeze`/`--check`/`--report`/`--run` for a single `bench-echo` lane (direct-vs-proxied
  echo, `minimum_samples=100`) wired to the config-driven topology (freeze-config region
  eu-north-1, t3.small). Its plan validation pins the campaign identity, the n>=100
  requirement, the single-attempt envelope and the four-hour ceiling, and is unit-tested
  offline. `--check` re-validates a frozen plan with zero cloud calls. No `terraform apply`,
  no paid run.
- scope: `infra/validation/bench_launch.py`, `infra/validation/bench_observation.py`,
  `infra/validation/tests/test_bench_launch.py`; reuses `infra/localstack/benchmark.py`,
  `staging_freeze.py`, `r7_authorization.py`.
- risk: medium (freeze still needs the staging credential bridge + read-only AWS discovery
  the operator runs; the envelope/image pins for the paid Phase 1 run are a separate
  approval)
- approval: none (code + offline tests); paid-run later, operator-launched
- effort: half a day to a day
- status: implemented 2026-11-25 (Q-010, plus Q-013 workload registration and the
  raw-container direct arm; envelope made non-gating)
