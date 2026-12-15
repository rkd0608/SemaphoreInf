# Post-M0 remediation, 2026-12-14

Local implementation and verification after the [M0 campaign](m0-campaign-20261214.md).
[Source hashes and check receipts](post-m0-remediation-20261214.json).
The user authorized work on the remediation sequence on December 14. This is the first bounded
batch: artifact preparation, usage visibility and retained M0 corrections. It is not a hosted
Haru result, a P8 pass, or completion of Plan 31. No paid resources were started.

## Artifact preparation

M0 uploaded Haru's approximately 10.56 GB bundle, then the API host failed to prepare it under
`/run/semaphore-service/prepare`: that tmpfs was 3.1 GB, with earlier bundles still retained.

- The staging operator now uses private `/var/lib/semaphore/preparation` and refuses tmpfs/ramfs.
- `prepare-artifacts --job ID --preparation-scratch ROOT` serializes operator jobs with an OS
  file lock. Each job gets a fresh private store, removed on success, corrupt input, cancellation
  or receipt failure. A successor holding the same lock reaps abandoned `verification-*`
  directories after a crash. The stable lock inode and unrelated directories stay.
- A manifest-based free-space check runs before downloading. It requires declared bytes plus
  256 MiB of headroom. This preflight cannot reserve space against unrelated disk users;
  write failures still prevent completion and trigger scratch cleanup.
- The staging API root volume is explicitly 80 GiB, encrypted and deleted with the instance.
  Other service disks retain their image defaults. This adds provisioned storage cost on the
  next deployment; no live disk was resized. Serving workers retain their own artifact stores.
- Managed remote-build preparation also checks free space before materialization, using its
  existing per-job cleanup. Its separate two-job concurrency policy is unchanged.

Local HTTP object delivery exercised correct bytes, corruption and a failed completion response.
Only correct bytes reached completion; scratch was removed for all three outcomes. Storage tests
cover exclusion between preparers, cancelled lock waits, abandoned scratch and manifest capacity
boundaries through 32 GiB using metadata. They do not transfer a 32 GiB file. The actual Haru
bundle and Linux disk-backed execution still require the focused hosted rerun.

## Usage visibility

The old JSON endpoint refused windows above 1,000 billed or unconnected records. The console
split time at most twice, so normal M0 traffic made its 24-hour, 7-day and 30-day views fail.

- JSON now accepts `page=1` and an optional opaque `cursor`, keeping the legacy unpaged
  response contract. Each page contains at most 1,000 billed and 1,000 unconnected records.
  `session_count`, `session_minutes` and `unconnected_count` are **page totals**. Sum only after
  reaching an empty/absent `next_cursor`; a failed page is not a complete report.
- Two independent `(ended_at, session_id)` positions handle billed records and unconnected
  diagnostics, including more than 1,000 records with exactly the same timestamp. Cursors bind
  organization, requested app and UTC window. Each page reauthorizes the caller, enforces app
  scope and keeps the incarnation/history predicates.
- The console follows cursors and combines pages before rendering complete totals. It refuses
  repeated cursors and failed pages rather than presenting a partial result.
- CSV export walks those same pages into a mode-0600 temporary file, then sends the completed
  file with its length. There is one header and one total; a later authorization or database
  error cannot leave a successful partial CSV. The spool is removed on every return. Export preparation
  is bounded by one minute and 128 MiB, with an explicit refusal above that limit.

Real local PostgreSQL verified 6,001 billed sessions and 2,001 unconnected diagnostics, all at
one end timestamp, without duplicate/missing rows or billed diagnostics. Existing tenant,
permission and incarnation tests pass. CSV tests export 6,001 rows and reject a failed second
page before sending CSV bytes. Console tests follow six 1,000-record pages.

These are live keyset reads, not a transaction snapshot held across HTTP requests. Settlements
inserted behind an already-read cursor require a refreshed report. The legacy CLI JSON window
request still uses the unpaged endpoint; CSV benefits from the server change. Future large-volume
console aggregation can avoid loading every detail row in the browser.

## Retained M0 corrections applied

The parked patches are preserved under `docs/plan/patches/`; their source changes are now applied:

- Fleet join logs include each placement's epoch. The controller-restart harness still needs to
  parse the fleet epoch list before its next run.
- GPU-only fleet bootstrap supplies the region required by image-mirror authentication.
- Load-client API requests that exceed their own 15-second bound are retryable while the parent
  session deadline remains live. Parent cancellation remains final. The retained test's shared
  request counter was corrected to use atomics after the race detector found a fixture race.
  This repairs a client-side failover path, not proof of database-outage admission independence.
- HTTP stream first-media timing starts at request send, including model time before headers.
  The old approximately 0.02 ms M0 curve metric remains invalid historical evidence.

The Terraform mock suite also exposed a stale IAM assertion using fixed statement positions
from before the supply-quota statement was added. The assertion now selects the launch/cleanup
statements by action and condition. No IAM policy or permission was changed by that correction.

## Verification receipts

All wrappers registered local jobs before startup, stopped their private PostgreSQL instance
when used, waited for tests and settled their exact registration. Logs are local and uncommitted.

- Targeted Go race/PostgreSQL run passed across directory, API, CLI, artifact and load packages:
  `/private/var/folders/v_/sxq9zc4d1xl7p3zgmd5prw480000gn/T/sema-post-m0-r04qz9ix/test.log`.
  Selection: `TestPgOrgUsage|TestPgUsageExport|TestPgDeletedAppName|TestPgOrganizationOperationsIsolation|TestUsage|TestPreparation|TestLocalStore|TestLoadGrant|TestLoadRetries|TestStream`.
- Console: 169 passed, 25 optional/live skips; typecheck passed. Logs:
  `.../sema-post-m0-h4531591/test.log` and `.../sema-post-m0-0mosiqyc/test.log` under the same
  temporary parent. A test-fixture TypeScript self-reference was corrected before the final pass.
- Selected M0/bootstrap Python regressions: 172 passed, one optional skip:
  `.../sema-post-m0-mls45uha/test.log`.
- Terraform mock suite: all ten cases passed, including API disk size/encryption/disposal:
  `.../sema-post-m0-4w7hxzoq/test.log`.
- Linux amd64 CLI build passed (`/tmp/sema-post-m0-linux-amd64`), with a nonfatal sandbox warning when Go attempted to write its module-stat cache.
- Shell syntax, Terraform formatting and diff whitespace checks passed.

The initial sandboxed HTTP and Terraform-plugin checks could not bind local sockets. The local
runs above used reviewed loopback/IPC access. No hosted call or cloud apply was substituted.

## Next bounded work

1. Central admission: retain the P8 failure (26.7/153.5 ms p50/p99 in the final L2 run), profile
   the existing path and prepare Plan 25 D1's versioned SQL contract and equivalence/fault gates.
   Keep the Go fallback. No decentralized default or default flip follows these local fixes.
2. Correct P5 measurement: its current 6.3-second maximum includes capacity queueing at twice
   offered load; it does not isolate a statement or lock wait. Retain the failure and existing
   F1 lock-stall proof until an attempt-level hosted measure supplies the missing evidence.
3. Gateway kill: the failed row has no session ID, `edge_retries=2`, and gives up after about
   1.17 seconds during the eight-second kill window. Diagnose retry scheduling and edge health
   together; do not claim this is graceful-drain proof or silently reclassify it as passed.
4. App namespaces: ADR-121 explicitly retains the global app key and disallows reuse across
   organizations. Supporting equal customer names requires a deliberate namespace/identity
   migration and tenant-isolation proof, not removing the uniqueness constraint.
5. Freshly freeze the corrected release before hosted Haru, L2/failover/gateway, team identity
   and controller-restart reruns. Existing paid approval, review and retention gates remain.
