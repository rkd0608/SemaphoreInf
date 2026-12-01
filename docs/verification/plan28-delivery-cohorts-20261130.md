# Plan 28 local deploy and redeploy cohorts

2026-11-30 ET. Run `9PIvSI` used the compiled CLI, a disposable OCI registry,
PostgreSQL, versioned MinIO and compiled Docker CPU workers. The fixture retained
the app incarnation across all three attempts. The deployed image was built from
the cached, pinned Python base, published, pulled by digest for the local placement
and verified by the worker. Each attempt ended at its first matching WebSocket Echo.

| Local cohort | Accepted weight bytes | Weight PUTs | Invocation to first useful output |
| --- | ---: | ---: | ---: |
| First deploy with build and publish | 47 | 2 | 6.459 s |
| Unchanged repeat using the published image | 0 | 0 | 0.293 s |
| Staged replacement after changing one file | 36 | 1 | 2.239 s |

The first command was `sema-app deploy` with the platform registry enabled. Its CLI
reported readiness at 6.191 s. The test included explicit digest prefetch between
preparation and worker allocation. The unchanged `deploy --no-build` reused the
same revision and artifact with a fresh replica generation. The changed sample
starts at `artifact upload`, includes `deployment stage`, warm-up and
`deployment promote`, and verifies the distinct revision and artifact served through
the same app. The unchanged file was nonempty, so the 36-byte result proves it was
reused. The MinIO relay counted successful signed PUTs. The deliberately delayed
200 ms Echo is fixture behavior. These are single CPU samples with tiny weights.

A separate attempt retained an HTTP 503 transfer failure before API acceptance.
In `psiMBP`, the initial build and push succeeded and Docker repeatedly failed
container creation. Its uniquely scoped image tag was removed and checked after
the original inventory filter missed it. In `V9UBuo`, a direct pull isolated the
failure to Docker Desktop's daemon loopback returning connection refused. The final
run used a disposable loopback relay in Docker's Linux host network. The existing
Docker configuration was used throughout.

The final run matched all 816 source hashes. It settled after confirming the
three owned allocations and worker PIDs, the registry and relay, the test image
references, PostgreSQL and MinIO were clean. The campaign report marks local
`P28-DELIVERY` passed and keeps `launch_ready` false. Report
`/private/tmp/p28-delivery-full-c/campaign-report.json` has SHA-256
`eb49e8fb3e62c5dae0449be593b66e1e15fe0ca675c8a9ff790135b1fca20085`.
It hashes the raw redeploy receipt, CLI timing reports and cleanup evidence.

```sh
infra/validation/.venv/bin/python infra/localstack/plan28_campaign.py \
  --run-prepared-cpu /tmp/p28-delivery-rehearsal
```

The local delivery checks are complete at the scope above. Hosted artifact
transfer, repeated deployment samples, paired dial/link and direct/platform
measurements, capacity and model-soak checks, and the costed campaign freeze are
separate open work. The campaign remains a draft.

[Plan 28](../plan/28-deployment-recycle-economics.md) and [cached-image timing baseline](plan28-deploy-timing-20261130.md).
