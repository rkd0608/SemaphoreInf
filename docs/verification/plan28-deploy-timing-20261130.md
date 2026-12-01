# Plan 28 deploy to first useful output

2026-11-30 ET. The prepared CPU rehearsal runs the compiled `sema-app deploy`
against local PostgreSQL and versioned MinIO, then follows the accepted revision
through CPU artifact preparation and a fresh compiled Docker worker. The workload
client sends a binary WebSocket message through the durable gateway and verifies the
matching response. The fixture delays just that response by 200 ms. Its health and
native readiness probes run separately.

The first CLI attempt sends a nonempty weight chunk to a loopback fixture that
returns HTTP 503. Its timing report records a failed upload phase, with no deployment
acceptance or ready milestone. The successful retry uses real signed MinIO uploads.
Its CLI trace retains validation, upload, API deploy and wait phases. The receipt
joins the CLI, preparation job, worker launch ledger and admitted session by app,
incarnation, revision, spec, artifact, allocation, replica, generation and epoch.

Each process measures its own elapsed timings. The outer rehearsal measures from
command launch and API acceptance to the verified response with one monotonic clock.
It also records the worker's database-clock milestones and the CLI's independent
time to readiness. Each raw report and the cleanup inventory is hashed.

| Milestone in final run `CKkX8k` | Elapsed |
| --- | ---: |
| CLI launch to deployment API acceptance | 0.069 s |
| CLI launch to the harness observing an admittable worker | 2.466 s |
| CLI process invocation to its ready result | 4.098 s |
| CLI launch to first verified workload output | 4.372 s |
| API acceptance to first verified workload output | 4.303 s |

The fixture received the exact Echo 206 ms after sending the message. The CLI's
retry spent 36 ms in artifact upload and its first attempt recorded 22 rejected
bytes. The sample uses a tiny local payload and a deliberately delayed response.

The sample covers the cached-image cohort with local weights. The full image
build-and-publish cohort, unchanged and changed deployment timings, hosted delivery
and production performance remain open.

The first local run, `BEJu5V`, proved the HTTP 503 path. The workload then failed at
startup due to invalid Python indentation in the fixture. The registered worker was
stopped, and PostgreSQL, MinIO and both owned worker allocations were verified clean.
The corrected runs `ScoPbS` and `CKkX8k` verified both outcomes, including artifact
preparation, useful output and resource cleanup. Final run `CKkX8k` matched all 816
source hashes, checked both fixture allocations and their worker PIDs, and settled
the registered local job. It also passed 98 selected Go checks, 56 local load tests
and 118 Python checks. The optional external Echo test was skipped.

The retained report `/private/tmp/p28-timing-final/campaign-report.json` has
SHA-256 `7c732ac7a4a978121e6f24caadb753767b0876b2aba4fa38a6e2966953fe254e`.
The raw timing sample has SHA-256
`d508cb42bf20528a178d64d8551b4d8791c8db02b67c0dc71f5643dc8e10d8c3`.

```sh
infra/validation/.venv/bin/python infra/localstack/plan28_campaign.py \
  --run-prepared-cpu /tmp/p28-deploy-timing
```

[Plan 28](../plan/28-deployment-recycle-economics.md) and [prepared delivery rehearsal](plan28-delivery-rehearsal-20261130.md).
