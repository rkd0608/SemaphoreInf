# Plan 28 fresh-worker placement-copy companion

2026-12-10 ET. Implementation and simulated local verification only. No cloud resources,
GPU allocation, hosted load, image publication or provider permission change.

The native suite now exposes `delivery-copy-reuse` as an explicit companion selection. It
reuses the CPU WebSocket fixture, mount-content verifier, preparation path, operator placement
copy read, app suspend/resume, positive release verifier and metered reply probe.
It is not added to M0 or to an existing default campaign schedule.

## Freeze and run boundary

A fresh suite config can carry:

```json
{
  "plan28_copy_reuse": {
    "placement": "nebius-cpu",
    "lifecycle_timeout_s": 600
  }
}
```

This block is copied into the hashed plan. Other existing CPU Nebius profile, topology,
artifact, image and source pins are still required. Preflight refuses a missing block,
unsupported time allowance, different placement, missing companion source pin or GPU-only
profile. Allowances are 300–900 seconds per lifecycle; the packet must reserve twice that
plus 300 seconds. Runtime also checks sufficient remaining time before deployment. The fixture
must be CPU and declare artifacts. Execution requires `--keep`; stack teardown stays explicit.
Use the existing suite with `--workload delivery-copy-reuse` in a separately frozen CPU
copy-placement window. A GPU-only M0 packet cannot run this CPU fixture. No new provider,
registry mirror, persistent volume or cross-region mode is introduced.

## What the workload checks

1. Deploy exactly one warm worker on the selected copy placement, with a command that verifies
   mounted file sizes and hashes before serving. Record the app incarnation, revision, artifact
   and verified image; require one live allocation and its exact placement copy.
2. Serve one matching, metered reply. Suspend through the normal app lifecycle and require the
   existing positive suspended/empty-allocation cleanup verdict before resuming.
3. Resume the same app and active revision. Wait for readiness, require a distinct allocation,
   and compare the complete copy record with the first observation, including object reference,
   image digest and `copied_at`. Both workers' running images must match the revision's verified
   config or manifest digest. A rebuilt copy with a new timestamp does not pass reuse.
4. Serve another matching reply and reconcile the two distinct session IDs to usage under the
   same app incarnation/revision. The normal outer workload cleanup still runs.

Raw observations accumulate in `steps.copy_reuse`, with a retained between-worker release
receipt. `verified` is set only after the lifecycle and usage checks pass. A partial/failing
observation remains unqualified. This proves neither zero network bytes nor billing savings:
it checks reuse of recorded verified placement content, not physical worker cache residency.

## Verification and remaining proof

The localstack/validation suites passed **1277 tests, 7 skipped**. Ruff and diff whitespace
checks passed. Simulated workflow tests cover success and refusal for a repeated allocation,
changed copy identity, unverified cleanup, wrong running image and mismatched revision usage.
Control tests reject absent bounds and a GPU-only profile. Existing suite regressions passed;
no new real Docker/MinIO or provider lifecycle run was performed.

The final source-pin preflight is a direct additional refusal before credentials or creation.
Hosted proof remains open: freeze the compatible CPU copy placement, rebuild the current
candidate, review the exact inputs and obtain fresh paid authorization. Keep the same stored
copy across a confirmed worker release and collect both worker observations/replies. A hosted
failure is evidence to diagnose; it does not authorize a retry or a new cache implementation.
