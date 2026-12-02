# Combined local campaign rehearsal

2026-12-01 ET. The sequential dispatcher completed product/security, prepared
CPU and admission/load slices in one invocation at a fixed source revision.
All three wrappers exited zero, verified owned cleanup and settled their jobs.
This supersedes the earlier separate-snapshot limitation for these slices only.

The Mac had 3.8 GiB free, below the normal prepared runner's 5.6 GiB headroom
requirement. Explicit `SEMA_VERIFY_PRIVATE_MINIO=1` now provisions a 1 GiB APFS
MinIO backend inside the registered job. Host preflight reserves 3 GiB: 1 GiB
for the image and 2 GiB for other scratch. MinIO retains its storage guard and
real write probe. The EXIT trap stops services, detaches the image, verifies
mount absence and hashes its retained bytes before settling. Detach failure
leaves the job registered. The default storage path is unchanged.

The run covered local product API, archive, identity/security, Console fixture
and compiled CLI quickstart; prepared delivery through useful output,
unchanged/changed redeploy, WebSocket/HTTP stream comparisons in dial/link
modes, gateway/worker/controller loss, corrected RS-01 load, physical database
promotion, usage and release; and admission pressure, typed refusals, breaker
recovery and rollout pinning. The selected 0, 500 and 2,000 waiter levels
recorded zero renewal failures or fenced samples.

## Evidence

Root: `/private/tmp/p28-combined-local-20261201-final-a`.
Combined report SHA-256:
`6cff94aec73354c72335cdfa85ef7374762c4fd5b5af305962cea4e1bcfe0f3a`.
Log: `/private/tmp/p28-combined-local-20261201-final-a.log`.
Base commit: `6bec410c222f5760bb8b277d54689298c8a436c8`, plus the pinned local
storage-helper, wrapper, tests and dispatcher changes.

| Slice | Native directory suffix | Source pins | Exit |
| --- | --- | ---: | ---: |
| Product/security | `HPj30N` | 930 | 0 |
| Prepared CPU | `Q653lR` | 839 | 0 |
| Admission/load | `8rouSz` | 839 | 0 |

Each native directory is `sema-public-import-verification.<suffix>` beneath its
slice directory. Every pinned source matched after execution; all 839 shared
source identities matched across the three slices. Prepared cleanup checked 19
worker PIDs/allocations, two gateway, two controller and two load PIDs, four
database directories/PIDs, allocation-labelled Docker objects and the disposable
registry. Product cleanup checked before/after Docker inventory. Private
PostgreSQL and MinIO stopped; the resource registry is empty and handoff is safe.

The detached backend is retained at
`prepared-cpu/sema-public-import-verification.Q653lR/minio-backend.dmg`, SHA-256
`b94528424c20a08dfd29d3024ebdd1399ca01bb5b15337c595db052eed5329ee`.
Its hash was independently read back after cleanup. The companion JSON indexes
native source, cleanup and result receipts.

The focused storage-helper/campaign tests passed 36 cases, including refusal
of insufficient host space, existing backend reuse and unverified detach.
The wrapper's Go gates and 206 Python checks also passed. Ruff, formatting,
shell syntax and diff whitespace checks passed.

## Limits and next work

This is the existing three-slice local fixture campaign. It does not establish
the complete combined hosted campaign or an authenticated full-stack deployment.
The report preserves broader blocked assertions; every hosted verdict stays
blocked. Four-arm capacity execution remains a separate run. GPU performance,
recycle and soak, complete economics, independent retained-provider inventory,
hosted private-worker/RDS proof, remaining release prerequisites and executable
hosted dispatch/freeze remain open.

Continue local combined-dispatch and retained-inventory preparation using these
fixed-source receipts. No cloud runtime, paid launch, retained-provider teardown,
Git publication or worktree creation occurred. The dirty root `sema-app` binary
and hook backup were preserved.
