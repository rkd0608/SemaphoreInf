# Plan 28 local abrupt gateway loss

2026-11-30 ET. Run `u4pwXm` extends the [orderly gateway and worker-loss
fixture](plan28-worker-path-faults-20261130.md) with a real gateway subprocess
SIGKILL in both dial and link modes. PostgreSQL, MinIO and prepared CPU Docker
workers are real; the machine provider remains a local-process fixture. The
gateway subprocess runs the directory, proxy and ingress libraries from the Go
test binary. This does not qualify a deployed gateway command or hosted provider.

Each arm verifies useful Echo output and the persisted placement before killing
the exact gateway PID. Its wait status must identify SIGKILL, and the client must
observe EOF without a WebSocket close frame. The durable session must still be
`connected` before a replacement gateway joins. That join advances the gateway
epoch, settles the session as `gateway_lost`, and caps its usage lifetime at the
last confirmed renewal (or session start, if later). No interrupted session is
restored.

Gateway loss drains a touched replica even under `reuse`. The fixture therefore
requires the same allocation, worker epoch and replica to advance from generation
1 to 2 before a fresh session serves useful output. Link mode additionally
requires the worker to reconnect to the rebound listener. The subsequent worker
SIGKILL and distinct-allocation recovery checks still run. All six sessions per
arm require one exactly matched usage row, unchanged after three settlement
rechecks. Killed-worker container cleanup remains fixture-owned and the allocation
retains `inner_cleanup=unobserved`.

| Single local observation | Dial | Link |
| --- | ---: | ---: |
| Gateway SIGKILL to fresh verified Echo, including replica recycle | 2.058 s | 1.810 s |
| Gateway epoch before / after SIGKILL recovery | 3 / 4 | 3 / 4 |
| Original / recovered replica generation | 1 / 2 | 1 / 2 |

These are single CPU fixture samples, not recovery SLOs. Controller restart,
corrected RS-01 load, database failover, authenticated-stack acceptance and hosted
provider/networking proof remain open. The complete `P28-FAULT` and paid-launch
gates remain open.

The first runtime attempt `t5fiUh` failed because the test expected a WebSocket
1006 close status. Native process loss instead returned EOF and close status -1.
Both killed gateway PIDs, eight started workers, registry/relay and local services
were independently verified gone, and the job settled. The correction checks the
absence of a close frame and also enforces the existing generation-restart and
last-renewal billing contracts. Failed evidence remains under
`/private/tmp/p28-gateway-crash-b/sema-public-import-verification.t5fiUh`.
An earlier sandbox-denied Docker preflight created no registered job or services.

The passing wrapper repeated deployment, WebSocket/SSE and prepared lifecycle
checks, 98 selected Go cases, 56 load cases and 156 Python checks. One external
Echo load test was explicitly skipped. All 822 source identities stayed fixed
during that run. Independent cleanup checked 11 allocations/worker PIDs and two
gateway subprocess PIDs, removed the owned registry/relay and stopped PostgreSQL
and MinIO before settling the registered job.

After that run, six Python files received formatting/import sorting and a
docstring. All Go/runtime source pins still match the passing rehearsal. Final
Python sources passed the same 156 checks, Ruff lint/format checks and campaign
receipt revalidation. The raw report retains its original source inventory;
refresh the full source freeze before any paid campaign.

Evidence:

- Report: `/private/tmp/p28-gateway-crash-c/campaign-report.json`, SHA-256
  `65728cdf82d216f65c522e464edab6f901cc655149398200bc3c7dd32234860f`.
- Raw receipts and cleanup:
  `/private/tmp/p28-gateway-crash-c/sema-public-import-verification.u4pwXm`.
- Source inventory SHA-256:
  `dc10b9a1e240db6e254f9abd21900b754ca8fdc4c5506ce3379ab4d48104f174`.
- Final Python tests: `/private/tmp/p28-gateway-crash-c/python-final-tests.log`,
  SHA-256 `3ae178d47da2212fef25f2ace89ea4a24f727ca80f3a142414debb92e0087a1d`.
- Final receipt/source checks:
  `/private/tmp/p28-gateway-crash-c/final-source-checks.json`.

Reproduce in a new absolute scratch directory with
`SEMA_VERIFY_GO_CACHE=<existing-cache> infra/validation/.venv/bin/python infra/localstack/plan28_campaign.py --run-prepared <scratch>`.
The wrapper registers its own local job and verifies owned-resource cleanup on
success or failure. No hosted action, paid run or Q-009 inventory was performed.
