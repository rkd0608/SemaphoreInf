# Plan 28 staging workload bindings

2026-11-30 ET. The campaign draft now selects an ordered subset of the existing
staging workload registry. The staging command validates the packet and selects
the workload list offline. It rejects live and remote-image preflight modes
for this draft. The package and receipt key bind the exact draft digest, suite
plan digest, run ID, workload order, a single attempt and retained stack.

| Workload | Evidence checked by the campaign reporter |
| --- | --- |
| `cm-01-burst` | Admission within per-replica and app slot limits, plus settled outcomes and actual successful sessions. |
| `cm-04-ramp` | Recorded queue waits and refusal reasons, arrivals started and eventual settlement. |
| `rollout` | Distinct original and promoted revisions, rollback to the original, and settled sessions on both revisions. |
| `worker-kill` | Victim allocation and replica, observed and settled in-flight loss, no unexplained loss, replacement readiness and successful requests after the victim stopped serving. |
| `gateway-restart` | Restart and a positive sample of sessions requested after the kill. |
| `controller-restart` | Serving through restart, new controller epoch and warm-floor recovery. |
| `postgres-restart` | Recorded restart duration, survival of services and recovered app readiness. |

Every accepted workload also needs the runner's positive verified release record.
Missing or unverified release blocks credit for subsequent workloads. A failed
assertion with verified release leaves independent later observations eligible.
The reporter refuses receipts from repeated or attached attempts. It records
whether the retained runner's local observers also stopped. If a run ends before
apply with a verified empty inventory and no workload results, every workload
stays blocked. The receipt digest identifies the supplied bytes used for the report.

The load case still needs typed overload, timeout and breaker outcomes, lease
renewal under pressure, and individual live-session pinning across revision
changes. The fault case still needs the final hosted topology and confirmation
that the database primary changed during failover. All hosted verdicts and
`launch_ready` remain blocked.

## Verification

The staging entry point accepted a frozen fixture with simulated provider
responses and selected exactly the seven pinned workloads. It refused the live
flag. The campaign CLI joined the fixture's receipt and recorded seven scoped
verdicts, with all hosted cases still blocked. The full local staging, validation
and harness test selection passed 474 tests with the compiled CLI and approved
localhost access.

The real prepared CPU regression `9auG0c` matched all 806 source pins. The
versioned MinIO probe, compiled Docker worker fixture, 98 selected Go checks,
56 loadtest checks and 118 selected Python checks passed. The optional external
Echo load case was skipped. The readiness join passed with full warm eligibility
still unknown. PostgreSQL and MinIO stopped, owned Docker resources were clean
and the harness settled the job. The campaign report at
`/private/tmp/p28slice-final/campaign-report.json` has SHA-256
`604bd24e0a66dd9615dbf005badc398466374f97c970382c69a28a4f3240e91a`.

## Offline entry points

```sh
infra/validation/.venv/bin/python infra/localstack/plan28_campaign.py
infra/validation/.venv/bin/python infra/localstack/staging_suite.py \
  --plan /tmp/new-suite/plan.json --artifacts /tmp/new-suite/assets
infra/validation/.venv/bin/python infra/localstack/plan28_campaign.py \
  --staging-plan /tmp/new-suite/plan.json --staging-result /tmp/new-suite/result.json
```

When preparing a new suite draft, include the reported `staging_slice_pin` as
`plan28_staging_slice` in the suite plan before computing its canonical digest.
The staging entry point validates that binding alongside the artifact and
topology checks. Keep the source, config and results of each previously frozen
run intact.

[Combined campaign draft](../plan/28-campaign-draft-20261130.json) and
[prior prepared CPU rehearsal](plan28-campaign-rehearsal-20261130.md).
