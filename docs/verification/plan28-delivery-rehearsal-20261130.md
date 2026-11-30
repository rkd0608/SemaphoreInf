# Plan 28 local prepared delivery rehearsal

2026-11-30 ET. Run `bmSRGW` exited zero with 814 matched source identities.
The selected delivery tests ran against local PostgreSQL, versioned MinIO and
a Docker CPU worker. The harness confirmed PostgreSQL and MinIO stopped, checked
one allocation and one worker PID for leftovers, and settled the local job.

| Campaign assertion | Local observation |
| --- | --- |
| Pinned public import and private/local upload | Simulated source and object transports verified exact manifest reuse between public import and ordinary upload and refused corrupt bytes. The durable import API used PostgreSQL with an injected publisher. The compiled CLI uploaded to MinIO. |
| Interruption and safe retry | The durable lease and cancellation tests passed. A simulated public import retried without publishing partial content. The compiled CLI resumed from a committed MinIO chunk. |
| Cold, unchanged and changed redeploy | The initial MinIO placement copy created objects. An identical copy left the object-version count unchanged. The changed manifest added only the changed file's part and receipt. Full deployment cohorts remain open. |
| Prepared placement content | A local worker store verified bytes downloaded via MinIO placement grants. PostgreSQL gated a simulated provider on placement preparation. The real compiled Docker worker separately started from verified prepared content. |
| Invocation-to-useful timing | Blocked pending a correlated trace from the deploy invocation to the workload's first useful output. |

The prepared worker also served a granted WebSocket Echo session and reached a
new admittable generation. The bounded readiness join passed and `warm_hit_rate`
remained null. All 98 selected Go checks passed, along with 56 load tests and
seven dedicated delivery tests. The optional external Echo test was skipped.
The draft retains all 13 hosted verdicts as blocked.

The retained report is `/private/tmp/p28-delivery-01a22df4/campaign-report.json`,
SHA-256 `6e9c0fe35634d02823610178f9918b09426f88ecb422f8a6c8962a226d47ab3f`.
Its receipt records each required Go pass and the hashes of its raw logs,
runtime pins, source inventory and cleanup evidence.

```sh
infra/validation/.venv/bin/python infra/localstack/plan28_campaign.py \
  --run-prepared-cpu /tmp/p28-delivery-rehearsal
```

[Plan 28](../plan/28-deployment-recycle-economics.md) and [prepared CPU gate](plan28-prepared-capacity-20261130.md).
