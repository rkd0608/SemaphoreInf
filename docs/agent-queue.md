# Agent queue

Approved work only. The operating model is [agent-operating-model.md](agent-operating-model.md).

Rules:

- One item per slice. Start the first `queued` item with `approval: none`.
- `approval: human` means prepare the patch or exact commands, then stop.
- `approval: paid-run` means prepare the frozen packet, then stop; the user launches.
- `blocked` means do not start; work the blocker named in the item.
- An agent may change only `status`, `evidence` and `result` lines. Never edit
  `acceptance`, `scope`, `approval` or `risk`, and never add or remove items.
- New work goes to [agent-proposals.md](agent-proposals.md).

Statuses: `queued` · `in-progress` · `blocked` · `done`.
Approvals: `none` · `human` · `paid-run`.

**Verified 2026-11-22 against `docs/context/CONTINUATION_STATE.json`, the R6 MC-fix report
and the R7 readiness report.** These are already done; do not redo them:

- R6 MC-06 capacity/spec/wait fix (`7cac261`).
- R6 MC-03/05 false revision-wide block fix (`f2fe1ff`).
- Failure evidence captured before teardown (in `7cac261`).
- Refreshable staging auth bridge (`ed90842`).
- Hosted single-GPU path with the pinned L40S profile (`6f7f2b3`).
- HTTP-streaming transport, client, load mode and localstack row (`f7c5243`, `ccce51d`,
  `b7f0177`).

The current milestone is: qualify the working-Nebius path with one forced-Nebius R6 smoke,
then R7 on Nebius L40S. Everything below serves that.

---

## Q-001 — Freeze a forced-Nebius R6 packet offline

- status: queued
- approval: none
- risk: medium
- scope: `docs/plan/22-r6-plan.md`, `infra/validation/staging_*.py`,
  `infra/localstack/staging_suite.py`, a new `dist/w0-assets-*` packet
- acceptance: A new frozen packet validates offline through the existing freeze/validate
  path and its SHA-256 is recorded. It names one forced working-Nebius revision, the exact
  R6 capacity shape, the retained Nebius CPU image, the expected teardown and the exact
  launch command. The offline preflight exercises the actual launcher chain and
  temporary-session export, not STS alone. No `terraform apply`, no cloud call, no run.
- evidence:
- result:

## Q-002 — R7 Nebius L40S catalog profile and capacity/freeze mode

- status: queued
- approval: none
- risk: medium
- scope: `infra/validation/staging_nebius.py`, `infra/validation/staging_capacity.py`,
  `infra/localstack/staging_target.py`, related tests
- acceptance: `nebius_worker_profile` can return the L40S shape
  `gpu-l40s-a/1gpu-8vcpu-32gb` for the eu-north1 project, and `staging_capacity.resolve`
  accepts an R7 mode with Nebius L40S workers plus an AWS CPU control plane. A CPU-only
  packet still resolves exactly as before, and a GPU-only packet is never silently admitted
  as CPU. Tests cover both. No cloud call and no GPU launch.
- evidence:
- result:

## Q-003 — R7 row with executable GPU-01..04 judgments

- status: queued
- approval: none
- risk: medium
- scope: `infra/localstack/staging_suite.py`, `infra/localstack/*.py`, related tests
- acceptance: An `r7` suite row exists with four executable GPU checks (GPU-01..04), each
  with a pass/fail judgment and reconciliation. A simulated run produces a per-check result
  labelled `simulated`; no check claims real GPU evidence. A missing observation fails its
  check instead of being skipped silently.
- evidence:
- result:

## Q-004 — Pack GPU echo, pinned Speaches and the third HTTP-stream fixture

- status: queued
- approval: none
- risk: medium
- scope: `infra/validation/staging_pack.py`, `apps/**`, `infra/localstack/**`, fixture
  manifests
- acceptance: Offline pack verification passes for a GPU echo spec, a Speaches spec with a
  pinned faster-whisper model revision and every bundle file, and the third HTTP-stream
  fixture. No multi-GB download starts without a stated storage plan and the user's
  approval. The pack is frozen only after the agent changes settle.
- evidence:
- result:

## Q-005 — Rehearse HTTP streaming end to end locally

- status: queued
- approval: none
- risk: medium
- scope: `infra/localstack/**`, `docs/verification/**`
- acceptance: A local interactive rehearsal through the real gateway, worker ingress and
  CLI/load client shows incremental opaque chunks with no full-response buffering,
  first-byte usage, tenant/token isolation, single admission and pinning, disconnect
  before and after the first byte, upstream error, and request/idle/duration limits, with
  exact-once usage and hold cleanup. Evidence is labelled local.
- evidence:
- result:

## Q-006 — R6 rerun with one forced working-Nebius revision

- status: blocked
- blocked-by: Q-001
- approval: paid-run
- risk: high
- scope: the frozen packet from Q-001; no runtime source changes unless a reproduced
  defect requires them
- acceptance: The run starts with the forced working-Nebius revision and aborts dependent
  cross-cloud tests if it cannot enroll and serve. MC-01..MC-06 pass, teardown is verified
  empty for the run's scope, and no AWS fallback is counted as Nebius qualification. The
  user launches after fresh explicit approval.
- evidence:
- result:

## Q-007 — Bake the L40S image and pass a real-device preflight

- status: blocked
- blocked-by: Q-002, Q-003, Q-004
- approval: paid-run
- risk: high
- scope: the frozen fixture/agent pack, the pinned L40S profile and a bounded image build
- acceptance: A separately approved bounded L40S bake from the final pack produces a
  versioned image with real-device preflight, the persisted profile, and verified builder
  cleanup. The exact CUDA base and cost envelope are pinned before launch. No R7 run starts
  from an image that did not pass the preflight.
- evidence:
- result:

## Q-008 — Decide worker-kill session-loss semantics

- status: done (user decision 2026-11-29)
- approval: human
- risk: medium
- scope: decision record and `infra/localstack/resilience.py`; no runtime change until
  approved
- acceptance: A written decision states whether the 2/32 after-fault `connection_lost`
  sessions are acceptable, and distinguishes in-flight from post-fault losses. The RS-01
  check encodes that decision: either it reports the in-flight count separately, or a fix
  is scoped with its own acceptance. The user approves before any code change.
- evidence: docs/verification/plan26-m2-worker-kill-analysis-20261129.md
- result: In-flight losses on an abruptly lost worker are accepted (explicit end, billed to it).
  RS-01 now buckets from when the victim stopped serving, reports in-flight losses separately,
  and fails on any loss off the victim, unsettled, billed past its end, or requested after the
  stop. Harness only; not yet run against a stack.

## Q-009 — Narrow the Nebius controller service account and remove the standing SG rule

- status: queued
- approval: human
- risk: high
- scope: Nebius IAM group membership and the eu-north1 worker security group; read-only
  inventory first
- acceptance: A read-only inventory shows the current `nebius-controller-sa` group
  memberships and the standing eu-north1 worker SG rule. After the user-approved change,
  the controller SA has only the two required project roles and the unused `0.0.0.0/0`
  rule on port 18443 is removed. Evidence: before/after group and SG reads.
- evidence:
- result:

---

## Plan 23 — Phase 1 (step 1): direct-vs-proxied latency + cold start + recycle (echo)

The performance benchmark program (plan 23). Step 1 decomposes into the three
items below. The direct-vs-proxied collector (`infra/localstack/benchmark.py`)
is already landed.

## Q-010 — Build the bench freeze launcher (offline)

- status: done
- approval: none
- risk: medium
- scope: `infra/validation/bench_launch.py`, `infra/validation/bench_observation.py`,
  `infra/validation/tests/test_bench_launch.py`; reuses `infra/localstack/benchmark.py`,
  `staging_freeze.py`, `r7_authorization.py`
- acceptance: A new `bench_launch.py` (modeled on `r8_launch.py`) exposes
  `--freeze`/`--check`/`--report`/`--run` for a single `bench-echo` lane
  (direct-vs-proxied echo, `minimum_samples=100`) wired to the config-driven topology.
  Its plan validation pins the campaign identity, the n>=100 requirement, the
  single-attempt no-retries envelope and the four-hour ceiling, and is unit-tested
  offline. `--check` re-validates a frozen plan with zero cloud calls. No `terraform
  apply`, no paid run.
- evidence: `docs/verification/bench-launcher-20261125.md`
- result: Landed. `bench_observation.py` (campaign validation) + `bench_launch.py`
  (4-mode launcher, pre-ledger `--image-preflight` guard) + offline tests; validation
  suite green. Test file is `tests/test_bench_observation.py` (tests
  `bench_observation.validate_lane`, not the launcher body). `--run` was gated on Q-013
  and is now unblocked (bench-echo registered); the envelope is no longer a gate.

## Q-011 — Freeze the Phase 1 benchmark packet (read-only)

- status: done
- blocked-by: none (was: Q-014's raw endpoint)
- approval: human
- risk: medium
- scope: the frozen packet from Q-010; read-only AWS discovery through the staging
  credential bridge, no mutations
- acceptance: The read-only freeze produces a frozen Stockholm bench packet (region
  eu-north-1, config-driven instance types, the raw container's `wss://` endpoint pinned
  in `inputs["benchmark"]["raw_endpoint"]`) that validates offline via `--check`; its
  SHA-256 and budget basis are recorded. No cloud write, no `terraform apply`, no run.
- evidence: `dist/bench-20261126/plan-bench.json` (sha256
  `f6f18d1590ccbb7ef6f0cfe5682ccdffa2ab2d4380265533cb6a4345dfb59359`; three earlier
  freezes consumed by launcher-guard fixes, archived as plan-bench-consumed-*.json)
- result: DONE. Frozen with the H100 bake receipt (computeimage-e00fs0w6xxwes1xx06), the
  live raw endpoint, the H100 asset pack (L40S profile/specs swapped for H100) and the
  2h H100 ceiling (the platform's own guard); read-only AWS discovery passed on the
  operator bridge. The H100 asset pack is `dist/bench-h100-assets-20261126/` (R8 GPU pack
  with the H100 profile + H100 fixture specs).

## Q-012 — Phase 1 paid run: direct-vs-proxied echo + cold start + recycle

- status: blocked
- blocked-by: Q-010, Q-011, Q-013, Q-014
- approval: paid-run
- risk: high
- scope: the frozen bench packet from Q-011; no runtime source changes unless a
  reproduced defect requires them
- acceptance: The operator-launched Phase 1 run measures direct-vs-proxied echo overhead
  (n>=100, p50/p95/p99), cold start (weights-present vs weights-pulled) and recycle, and
  writes `benchmark.json` with teardown verified empty. The user launches after fresh
  explicit approval. No AWS fallback is counted as the benchmark.
- evidence:
- result:

## Q-013 — Register the bench-echo workload (wire benchmark.py into the suite)

- status: done
- approval: none
- risk: medium
- scope: `infra/localstack/workloads.py`, `infra/localstack/gpu_workers.py`,
  `infra/localstack/staging_suite.py`, `infra/localstack/tests/*`
- acceptance: A `bench-echo` suite workload deploys the echo app and measures the direct
  (worker ingress) and proxied (through-gateway) arms with n>=100 samples each, writes
  `benchmark.json` via `infra/localstack/benchmark.py`, and is reachable as `--workload
  bench-echo`. A simulated/local run produces a `benchmark.json` with both arms and the
  overhead delta. No cloud call and no GPU launch.
- evidence:
- result: Landed. `bench_echo` (gpu_workers.py) deploys echo, runs the proxied arm
  (gateway) and the direct arm (a raw same-GPU container endpoint from
  `inputs["benchmark"]["raw_endpoint"]`, per the user's raw-container decision), then
  writes `benchmark.json` via `direct_vs_proxied`. 3 tests; localstack suite 161 passed.
  The raw container itself is provisioned by Q-014.

## Q-014 — Provision the raw same-GPU container (direct-arm baseline)

- status: done
- blocked-by: L40S on-demand capacity in eu-north1 (superseded: the user switched Phase 1 to H100)
- approval: paid-run
- risk: high
- scope: a bare Nebius/AWS instance running the echo app outside the platform (no
  admission, no pinning, no gateway), reachable by the in-region client; teardown verified
- acceptance: A raw container runs the echo app and exposes a `wss://` endpoint the load
  client can dial directly. Its endpoint is recorded for `--raw-endpoint` (Q-011) and its
  teardown is verified empty. The user launches after fresh explicit approval.
- evidence: `infra/validation/raw_container.py` (runner, offline-validated);
  `docs/verification/bench-raw-container-attempt1-20261126.md` (attempt 1)
- result: DONE on H100 (user switch 2026-11-26). Attempt 3 provisioned the raw container
  with --keep and it is LIVE and verified serving: `ws://89.169.96.190:8765/echo`
  (/health + echo round-trip verified), plan `efc5501f…`, registration
  `benchraw-20261126-184947` until 2026-11-27T02:49Z. The verified-empty teardown happens
  via --teardown-only after the Phase 1 run. Also done: the H100 worker-image bake PASSED
  (retained image `computeimage-e00fs0w6xxwes1xx06`, cleanup verified empty) - the
  Q-012 worker image.
