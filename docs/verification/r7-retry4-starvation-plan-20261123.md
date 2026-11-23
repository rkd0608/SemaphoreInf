# R7 retry4 result and next investigation

2026-11-23. User requested diagnosis and a plan after gpu-echo waited 1800 s,
then asked about cleanup and slow baking/booting. No new retry or fix launched.

Read whole: `dist/r7-session-20261123-retry4/run-r7/result.json` and
`worker-evidence.json`. Run `s5-20261123-2128-bb14` is partial. Its final report
records `teardown.verified_empty=true`, `errors=[]` and empty AWS/Nebius listings.
The terminal returned to its prompt. Active-resource registration is cleared by
the runner. The qualified bake image remains intentionally retained.

The revision was active and prepared, with readiness `waiting_for_replica`,
`ready_replicas=0`, `starting_replicas=0`, `available_slots=0`, `replicas=[]`,
`allocations=[]`, `recent_failures=[]`, `cleanup_pending_allocations=0`, and no
truncated allocation/replica result. All four captured controller-journal searches
returned empty arrays. Worker capture recorded `instances=[]`, `disks=[]`,
`serial_console={}`, `errors=[]` and the temporary security group still present
before cleanup. These observations do not establish that a worker never existed,
that the controller was healthy, or which decision prevented allocation.

## Measured time and avoidable work

| Phase | Time |
| --- | --- |
| Registry/spec preflight | 1.4 s |
| Infrastructure apply | 15 min 34 s |
| AWS CPU worker AMI | 6 min 33 s |
| Role bootstrap | 3 min 48 s |
| gpu-echo start to failure | 37 min 41 s |

The last interval includes sign-in and deployment plus the explicit 1800 s wait;
individual sign-in/deployment timings are unavailable. Infrastructure substep
durations are not recorded, so no specific resource is assigned that entire delay.

Source: `Staging.up()` always calls `runner.ami()` before `runner.boot()`.
`StagingRun.ami()` uploads the agent, waits for builder readiness, installs Docker
and the ECR helper, pulls the helper image, creates an AMI, waits for image
availability, then terminates and waits for the builder. Yet the GPU fleet catalog
in `staging_nebius.fleet_catalog()` excludes the AWS worker placement. That CPU
bake is a concrete candidate to remove from R7's critical path.

`bootstrap_staging()` starts analytics before a sequential API/gateway/controller
loop. Independent role bootstraps could overlap after their dependencies are met.
The runner buffers subprocess output, explaining the quiet `tearing down` phase.
During observation Terraform state shrank to database/network dependencies, then
to no managed resources, followed by successful provider verification.

## Ordered plan before another paid attempt

1. **Reproduce the allocation decision locally.** Use the frozen R7 catalog,
   gpu-echo spec, production `RunFleet` path and real local PostgreSQL with a
   recording fake provider. Establish whether prepared warm demand reaches a
   provider create call. Inspect controller configuration/liveness, fleet caps,
   turn eligibility and artifact readiness in order. A passing default-capacity
   test or a fake journal line is insufficient. Fix only a reproduced failure;
   the hosted cause is currently unresolved.
2. **Preserve decisive diagnostics before teardown.** Add a durable checkpoint
   after each stage and before cleanup, controller service/loop health, full
   bounded recent journal (sanitized), allocation/placement decisions and exact
   resolved caps. Existing four phrase searches missed this run's cause. Add
   separate no-progress detection for prepared demand with no allocation, using
   confirmed reconciliation progress; distinguish that from an actual worker
   booting slowly. Do not merely extend the timeout again.
3. **Shorten the observed critical path.** Introduce an explicit R7 mode that
   needs no AWS CPU-worker AMI/builder, updating bootstrap, freeze/validation and
   accounting together rather than supplying a dummy AMI. Parallelize independent
   role bootstrap with dependencies preserved. Show timestamped substeps and live
   sanitized Terraform/SSM progress. Reuse the qualified Nebius image only while
   its runtime/agent/profile pins remain valid.
4. **Only then prepare one bounded, separately approved run.** Require the local
   exact-path reproduction, diagnostics and offline packet validation to pass.
   First hosted gate is gpu-echo obtaining a real allocation, worker enrollment,
   GPU readiness and a serving slot. Stop and capture the last completed transition
   if progress stalls; continue to STT/LLM only after this gate succeeds. Preserve
   full R7 acceptance and verified cleanup. No paid retry is authorized by this plan.

The earlier local preparation fixed the capacity mismatch; it did not qualify
hosted controller-to-worker allocation. Reservations now total $464.309999 after
the operator's $20 suite claim, not billed spend. AWS MCP independently reported
expired credentials; cleanup confirmation comes from the existing authenticated
runner's final report, not that failed MCP call.
