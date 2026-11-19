# Local phase 2 suite: cold start, ramp, burst, churn, long sessions (Plan 20)

Run `20261118-0042-09d9`, 00:42–01:12 UTC on 2026-11-18, commit `c46ff8a` plus the suite
harness, on the user's Mac. One Auth0 sign-in served every workload. Each workload deployed
its own echo app with `recycle: reuse` (ADR-089) and capacity-aware admission (ADR-090), and
its app was suspended and its workers confirmed gone before the next began. All five
completed with no session refused, and teardown verified nothing left. Reports:
`dist/localstack/runs/20261118-0042-09d9/<workload>/report.md`.

These are local numbers: platform overhead and behavior, not VM boot, network distance or GPU
work.

## Results

| Workload | Sessions | Queue wait p50 / p95 / max | First echo p50 | Notes |
| --- | --- | --- | --- | --- |
| Cold start (0 warm) | 1 of 1 | 2.8 s | 2 ms | Request to serving worker from nothing |
| Ramp (Poisson, ~1 per 2.5 s, cap 4) | 24 of 24 | 2.3 / 15.3 / 16.1 s | 4 ms | Scaled to the cap of 4 |
| Burst (12 at once, 1 warm, cap 4) | 12 of 12 | 16.4 / 29.4 / 29.4 s | 4 ms | 3 workers added within 4 s; three 10 s waves |
| Churn (200 × 1 s, 8 at a time) | 200 of 200 | 45 / 175 / 316 ms | 3 ms | ~7 sessions per second |
| Long sessions (8 × 3 min) | 8 of 8 | 227 / 442 / 442 ms | 3 ms | No gaps above 284 ms |

### Cold start, by step

From allocation intent to admittable, 2.50 s:

| Step | Seconds |
| --- | --- |
| Worker process running | 0.006 |
| Enrollment challenge issued | 0.030 |
| Credential redeemed | 0.009 |
| Agent joined | 0.731 |
| Artifact grants issued and verified | 0.032 |
| Replica claimed | 0.129 |
| App started and gateway path admittable | 1.561 |

The client waited 2.8 s in all. Locally the worker is a process, not a VM, so boot is absent;
on EC2 boot and image pull add to this.

### Platform cost

- **PostgreSQL is not a bottleneck.** No lock waits in any workload; at most 4 active
  queries; 25 connections. The busiest statements are member lease renewals (0.17–0.26 ms
  mean) and the session-end replica update (0.69 ms mean under churn).
- **Platform processes stay small.** Each under 2.3% average CPU and 40 MiB; the controller
  is the busiest, at 2.3% during long sessions. Controller pass p95 0.02–0.44 s.
- Gateway admission p50 16 ms with free capacity (churn), rising to 2–4 s when sessions
  queue for capacity (ramp, burst), as ADR-090 intends.

## Findings

1. **Scale-down is slow: one idle worker retired every two minutes.** After the burst the
   fleet stayed at 4 workers and retired one at 19:46:57, 19:48:57 and 19:50:57 local time,
   reaching the warm floor 321 s after the load ended. The pacing is the scaler's idle
   period (1 min) plus its retire cooldown (2 min, not configurable). On GPUs that is three
   idle GPUs for over five minutes after every burst. Options: retire all surplus at once
   after the idle period, shorten or make the cooldown configurable, or size the cooldown
   from observed demand.
2. **Bursts queue behind full capacity, as designed.** With a cap of 4 workers and one
   session each, 12 simultaneous sessions ran in three waves; the last waited 29 s. No
   session was refused, because capacity was always coming. Faster scale-up does not help
   at the cap; more slots per worker or a higher cap does.
3. **Cold start is dominated by the app's own start (1.6 s of 2.5 s)**; enrollment and
   artifact checks take under 0.2 s together. On GPUs the app start (weight loading) will
   dominate even more.

## Scale-down fix, 2026-11-18

Finding 1 is fixed. Idle surplus workers are now all retired in one scaler pass, down to the
desired count, once each has been idle for the idle period. The retire cooldown (now
`controller --retire-cooldown`, default 2 min) only follows a scale-up: a recent idle
retirement no longer delays the next. Tests: `TestPgIdleSurplusIsRetiredTogether` (4 workers,
nothing retired inside the cooldown, then 3 in one pass, warm floor kept) and the updated
`TestPgIdleRetirementWaitsForTheCooldown`.

Burst rerun `20261118-0101-d0e6`: 12 of 12 served, queue wait p50 17.9 s and max 28.0 s as
before. The three burst workers were created at 20:02:22 local time and all three retired in
the single pass at 20:04:23, the moment the cooldown ended. The fleet reached its warm floor
**87 s** after measurement resumed, against 321 s before. Teardown verified nothing left.
The remaining wait is the cooldown itself; lowering `--retire-cooldown` trades it against the
risk of retiring capacity a returning burst would reuse.

## Rollout under load and mixed tenants, 2026-11-18

Run `20261118-0108-c20f`, both workloads behind one sign-in, warm reuse throughout.
Teardown verified nothing left.

### Rollout under load

Forty 6 s sessions, two at a time. About 20 s in, a second revision (an environment change)
was staged, prepared and promoted; 20 s later the original was rolled back the same way.

| Measure | Result |
| --- | --- |
| Sessions served | 40 of 40, none dropped or refused |
| Stage to promoted, new revision | 4.7 s (candidate ready after 4.6 s) |
| Stage to promoted, rollback | 4.9 s |
| Sessions by serving revision | original 9, new 7, rollback candidate 24 |
| Queue wait p50 / p95 / max | 64 ms / 4.0 s / 6.4 s |

Every session completed on one revision, so live sessions stayed pinned through both
switches. The queue-wait tail comes from the switches: while the candidate warms on its surge
worker and the old worker drains, the app has fewer free slots than its steady two.

### Mixed tenants

Tenant B (its own organization, one warm worker) ran 15 sessions alone, then the same 15
while tenant A burst 16 sessions on the same cluster (cluster cap 4 workers; A allowed up
to 4).

| Phase | Served | Queue wait p50 / p95 | First echo p50 / p95 |
| --- | --- | --- | --- |
| B alone | 15 of 15 | 67 / 91 ms | 4.0 / 7.5 ms |
| B during A's burst | 15 of 15 | 57 / 106 ms | 3.4 / 7.2 ms |
| A's burst | 16 of 16 | 20.8 / 41.7 s | 3.1 / 9.2 ms |

B was unaffected by A's burst. A grew to 3 workers, the cluster cap of 4 less B's one, and
queued the rest, as designed: one tenant's spike consumed shared headroom but never B's own
capacity. A's 42 s worst wait is the cap; a production cluster sizes it from demand.

## Browser WebRTC, 2026-11-18

The local stack now runs a TURN relay (`sema-app turn-relay`, scraped by Prometheus), the
gateways use it with the browser driver's origin allowed, and each local worker publishes a
loopback UDP port for ICE. The load generator drives headless Chrome, which trusts only the
run's test certificate.

### Steady (run `20261118-0124-a8ff`)

12 browser sessions, two at a time, against the media fixture (red and blue VP8 switched
over a data channel).

| Measure | Result |
| --- | --- |
| Served | 12 of 12 |
| Media path | TURN relay over UDP for every session (selected candidate reported as `prflx`, as in the earlier local WebRTC proof) |
| Colour switches decoded | 8 of 8 per session |
| First decoded video p50 / p95 | 154 / 375 ms |
| Queue wait p50 / p95 | 35 ms / 2.9 s (the second worker starting) |
| Relay | 12 assigned, 0 assign failures, 0 dropped datagrams, first worker datagram p50 0.18 s |

### Burst

Six sessions at once, one warm worker, cap three. The first run refused 3: with every worker
busy and none starting, the gateway answers `capacity_busy` with a retry time (ADR-090), and
the browser path did not retry. Fixed: the browser client reads the refusal's code and
`retry_after_seconds` from the JSON body (a cross-origin page cannot read `Retry-After`), and
the load driver retries with a fresh one-use grant within its dial deadline. WebRTC admission
is no longer cut off by the handshake timeout, matching the WebSocket route.

Rerun `20261118-0132-ea6a`: 6 of 6 served; three after one or two retries (queue wait 11–14 s),
all over TURN UDP with every colour switch decoded.

### Findings

- Local workers declared no UDP ingress, so the controller never placed a WebRTC app. Fixed
  with a test.
- The controller skipped an app no provider can place *silently*: the pass counted it as
  unallocatable but neither logged it nor reported it, so the first run simply waited.
  **Fixed 2026-11-18:** when a revision cannot be placed (no provider has the capability it
  needs, or a pinned secret version is unavailable), the controller records the fixed reason
  (migration 0053) and logs it once. `app status` reports it as `runtime.placement_blocked`
  with the revision, reason and first-seen time, and it clears once a worker is allocated.
  `TestPgPlacementBlockIsReportedAndCleared` covers report, repeat and clearing. The local
  harness now fails at once with the reason. Still open: refusing such a deploy up front, which
  needs the API to know the controller's provider capabilities.

## Web console on the API's origin, 2026-11-18

Run `20261118-0142-df27`. The edge now serves the console build for every non-`/v1` path, as
the hosted ingress would (Plan 19, section 4, item 1): `/v1/*` goes to the API (session paths
to the gateways), other paths to the built files with the entry page for client routes. The
console's responses carry a strict policy: `default-src 'self'` with self-only scripts,
styles, fonts and connections; `frame-ancestors 'none'`; `base-uri 'none'`;
`object-src 'none'`; plus `X-Frame-Options: DENY`, `nosniff` and `no-referrer`. The build has
no inline scripts and no `eval`.

Browser sign-in now returns to the console at `/` after setting the session cookie, instead of
the JSON `/v1/auth/session` page (Plan 19's listed gap); `TestPgHostedOIDCOrganizationSignIn`
asserts it.

| Check | Result |
| --- | --- |
| `GET /` | 200, the console page, with the policy and `DENY` |
| Client route `/orgs/<org>/apps/<app>` | 200, the entry page |
| `GET /v1/auth/session` without a session | 401 JSON from the API |
| Console live API contract (19 cases, organization service keys) | 11 passed, 8 failed |
| Manual review in the test Chrome profile | 56 s. The tester signed in through the console's web login and saw the Overview |
| Retest `20261118-0147-c244` | The tester signed in again and reported every page working: Overview, Apps, Usage, Keys, Team, Audit and Settings. Same automated results; teardown verified |

The 8 failures are the cases that need a person's owner credential: listing organizations,
members, invitations, keys, audit and archive status, and the second-organization member
check. Organization service keys are deliberately refused those reads ("organization action
not permitted"). The 11 passes cover app and usage reads, the CSV header, viewer write
restrictions and a second organization's refused access to the first's app, logs and usage.
Running the remaining 8 needs a hosted browser session in the test process.

Harness: Chrome's diagnostics flooded the run terminal and hid the "press Enter" prompt; they
now go to `console/chrome.log`.

## Organization and team journeys (Plan 20 phase 3), 2026-11-18

Run `20261118-0154-3b9d`. Two people through the real CLI: the tester as owner and a second
Auth0 test user, kept apart with the new `SEMA_CLI_PROFILE` (a separate stored CLI session
per profile) and a separate Chrome profile. **29 of 29 checks passed**; teardown verified.

| Area | Checks |
| --- | --- |
| Invitation | Owner invites as viewer; the invitee cannot read the organization before joining (404, existence not revealed); redeems; cannot redeem twice (404) |
| Roles | Viewer reads the app; viewer cannot create a key or suspend the app (403); promoted to admin, creates a key; admin cannot transfer ownership (403) |
| Ownership | Owner transfers to the second person, who transfers it back; owner removes them; the removed person cannot read the app (404) |
| Service keys | A read-only key reads the app, cannot suspend it (403), and is refused after revocation (401) |
| Quota | Operator limits the app to one held session; all 4 sessions served |
| Audit | Records `app.deploy`, `invitation.create`, `invitation.redeem`, `membership.role_change`, `organization.transfer_ownership`, `membership.remove`, `service_key.create`, `service_key.revoke`, `session_limit.set`, `organization.create` |
| Archive | A third organization with a live worker archived in 4.3 s, after its worker was released; it then refuses new work (409) |

Every refusal came from the platform's authorization with the expected status. These steps
also cover what the 8 console contract cases needed an owner credential for: organization
listing, members, invitations, keys, audit and archive status.

### Finding: quota refusals lose their place

With one held session allowed and sessions arriving in pairs, session 1 was refused at 0 s
and retried twelve times before admission at 12.5 s. Sessions 2 and 3 arrived later, at 4.1 s
and 8.1 s, and were admitted at once, each taking the slot as it freed. A session-quota
refusal is answered immediately with `Retry-After: 1`, so the client leaves the queue and any
new arrival between its retries goes first. Under sustained load a client can starve. Capacity
waits (ADR-090) hold the session server-side instead; quota limits should too, admitting in
arrival order.

### Fix: quota waits are admitted in arrival order

A session held back by a session quota now waits on the server, like a capacity wait
(ADR-090), up to the client's deadline. Waiters keep their arrival time (migration 0054), and a
new session cannot take a freed slot ahead of an older waiter, whether it waits for capacity
or for a quota. A quota waiter is not counted as demand for workers, since another worker
would not admit it sooner. `TestPgQuotaWaitsAreAdmittedInArrivalOrder` covers the order and
the demand count; all Go tests pass, with the race detector on the admission packages.

Team rerun `20261118-0206-22fe`: 29 of 29 checks passed. The quota check now asserts arrival
order directly: four sessions in pairs under a one-session quota were all served in order,
queue waits 78 ms, 4.19 s, 4.16 s and 4.15 s (one session's length each), with **no client
retries**, against one session retrying twelve times and waiting 12.5 s before. Teardown
verified.

## Fault workloads (Plan 20 phase 4), 2026-11-18

Each fault is injected mid-load (40 six-second sessions, four at a time; a 12-at-once burst
for the controller), with warm reuse and capacity-aware admission. After each fault the
harness checks that every session ended with an outcome, no session or slot hold is left open,
no provider resource has two live allocations, and usage matches the sessions clients saw.

### First run `20261118-0526-c554`: three problems

- **Restarted controller lost its local workers.** The local provider kept its workers only
  in memory. A restarted controller listed none, concluded they were gone and started four
  more, while sessions on the orphaned workers failed. Four clients got HTTP 502, yet four
  sessions were billed (`unattributed` in the usage reconciliation). A cloud provider lists
  its instances, so this was the local stand-in's defect. Fixed: each worker's process ID is
  recorded in its directory and a new provider adopts live workers;
  `TestLocalWorkerProviderRediscoversWorkersAfterRestart`.
- **The edge could replay a session upgrade.** The health settings added this phase let
  Caddy retry any failed GET, which includes a WebSocket upgrade a gateway may already have
  admitted and billed. Fixed: only failed connections are retried
  (`lb_retry_match` matches nothing), as the ALB fails over only for unhealthy targets.
- **Harness:** the replica check read `state` instead of `phase`, so two checks failed while
  the platform had recovered (the worker-kill replacement was allocated about 1 s after the
  kill). A flagged usage mismatch now becomes a check instead of aborting the workload.

### Rerun `20261118-0539-818c`: 30 of 30 checks passed

| Fault | Result |
| --- | --- |
| Worker killed (one of two) | Allocation released in 1.6 s; replacement ready in 5.1 s. The 2 sessions on the lost worker ended `connection_lost`; all 32 later sessions served |
| Gateway A killed for 8 s | The 2 in-flight sessions on it ended `connection_lost`; all 32 later sessions served through gateway B; the restarted gateway runs |
| Controller killed 2 s into a 12-session burst, restarted after 5 s | All 40 sessions served; the new controller joined a new epoch and adopted the 4 existing workers; never more than 4 |
| PostgreSQL restarted (0.5 s) | All platform processes survived; all 40 sessions served, including the 4 in flight |

In every case usage matched exactly what clients saw, nothing was left open or held, and no
resource had two live owners. Teardown verified.

## Remaining faults (Plan 20 phase 4), 2026-11-18

The local worker provider gained fault settings (`SEMA_LOCAL_WORKER_FAULTS`): `boot-delay=`
holds a worker before it starts, as an EC2 instance boots; `list-lag=` hides a new worker from
listings, as EC2's eventually consistent describe calls do; `no-enroll` starts a worker that
never enrolls.

### First run `20261118-0600-304b`: the EC2-timing worker was dropped

- **A worker hidden by the listing lag was terminated as gone.** The reconciler terminates a
  running allocation missing from a listing unless the provider can inspect it by reference.
  EC2 implements that inspection; the local provider did not, so it was not a faithful stand-in.
  Fixed: the local provider implements `InspectRef` and `InspectAllocation`, under the same
  lag. **Finding for the planned Nebius provider:** the exec-provider protocol has no inspect
  call, so an exec-backed cloud with lagging listings would have its new workers terminated.
- Harness: MinIO restart, a usage read for an app never deployed, and failures from the
  previous revision tripping the never-enroll check. Fixed.

### Second run `20261118-0600-304b` (rerun): edge and TURN failed

- **TURN outage: two refused sessions were unattributed.** The gateway admitted them, then
  refused them (HTTP 503) when the relay could not be set up. The usage export correctly
  lists them as unconnected with zero minutes, but the refusal did not name them, so the
  client could not match them. Not a billing error, but a customer could not reconcile either.
  Fixed: a refusal after admission carries the session ID (JSON `session_id` and
  `X-Semaphore-Session-ID`), and the browser client records it.
- **Edge outage: the load generator gave up at once.** With the edge down, grant issuance
  failed immediately and was not retried, so four workers spent the remaining 32 sessions in
  the same millisecond; the final usage read then hit the down edge and the run aborted.
  Fixed: grant issuance retries an unreachable API or HTTP 502/503/504 within the session's
  dial deadline (a 403 is not retried), and the usage read within its settle window. The
  workload now waits until the edge answers instead of assuming it 3 s after restart.

### Rerun `20261118-0618-45be`: 27 of 27 checks passed

| Fault | Result |
| --- | --- |
| EC2 timing: 20 s boot, 15 s listing lag | First worker served after a 51.8 s cold start; no booting worker released as dead; the lag caused no extra worker; all 6 burst sessions served |
| Worker never enrolls | Each of three failed starts reported `never_ready`; starts halted after three (229.7 s), none left running; a new revision recovered and served |
| MinIO stopped | Artifact upload refused with HTTP 503 while down; the running app kept serving; upload succeeded after it returned |
| Registry stopped | Image push reported unconfirmed while down; publish succeeded after it returned |
| Edge stopped for 5 s | Edge serving 0.7 s after start. The 4 in-flight sessions ended `connection_lost`; all 36 others served, including all 28 requested after recovery |
| TURN relay stopped | Both browser sessions refused with HTTP 503 and matched to their zero-minute records; all 3 after it returned served |

Usage matched what clients saw in every workload, with nothing left open or held and no
resource with two live owners. Phase 4 is complete.

## The harness on a target interface (Plan 20 phase 5), 2026-11-18

The workloads now run against a target (local or staging) and call nothing local directly.
After-load checks read the new operator endpoints: integrity, release reasons and database
statements. The refactor was checked on the local stack before any staging run.

Run `20261118-0708-7a4b`: steady, tenants, every fault and outage workload. **All 12 completed,
57 of 57 checks passed, teardown verified.** The report's new sections were filled:
- per-service CPU and memory from each service's own metrics;
- the 15 slowest statements, read through the operator API;
- the target and environment the numbers ran on.

One cosmetic fix followed: the service table counted cAdvisor's own process metrics as a
service, so the query now reads only the platform's scrape job.

## Workers enroll themselves (ADR-091), 2026-11-18

Workers now claim their own enrollment challenge with a provider proof; nothing relays.
Run `20261118-1421-346d`: steady, worker kill, controller restart, EC2 timing, never-enroll and
tenants. **All 6 completed, 30 of 30 checks passed, teardown verified.**

- **17 workers enrolled themselves and joined.** That includes the replacement started after a
  worker was killed (ready in 5.1 s) and the workers that booted for 20 s first. The local
  provider no longer relays, so the claim route was their only way in.
- **The 3 never-enroll workers claimed a machine they were not.** The API refused every claim
  (HTTP 401, 7 or 8 attempts each). Each worker gave up, and the platform reported three
  failed starts.

## First staging suite run (Plan 20 phase 5), 2026-11-18

Run `s5-20261118-1441-ebe9`, packet `047907086d67…`.
- Hardware: four `t2.small` services, a `t2.small` relay, three `t2.small` workers and
  `db.t4g.medium` Postgres 17.11.
- Result: **partial**. Teardown verified empty; the harness registration is resolved.

| Workload | Result | Measure |
| --- | --- | --- |
| steady-reuse | complete | deploy to ready 67 s; 30 sessions, admission p50 17 ms; suspend to released 208 s |
| cold-start | complete | admission 45 s, which is the EC2 launch (controller launch p50 45 s) |
| ramp | complete | 24 sessions, 16 at a time; admission p50 3.7 s, p95 5.0 s, p99 25 s |
| burst | complete | 12 at once; admission p50 4.0 s, p95 26 s |
| churn | complete | 200 sessions, 8 at a time; admission p50 12 ms, p95 25 ms |
| long-sessions | complete | 8 sessions, duration p50 210 s; no gaps above 0.5 s |
| the other 11 | failed | HTTP 401: the CLI session expired 29.5 minutes after sign-in |

Other measurements:
- Workers: 11 self-enrolled (ADR-091), from first seen to enrolled a median of 18 s and at
  most 65 s.
- CloudWatch: RDS CPU averaged 6%. The API host's CPU credit balance never fell below 39.

**Cause and fix:** a hosted CLI session lasted 30 minutes from sign-in and was never renewed.
The capacity workloads took 28 minutes, so the first call after that failed.
[ADR-092](../adr/0092-long-lived-cli-sessions.md) gives a CLI session a 14-day idle window that
renews on use, with a 90-day cap. As a guard for older targets, the suite signs in again after
15 minutes.

## Second staging suite run, resumed after a network loss, 2026-11-18

Run `s5-20261118-1555-2ffd`, packet `2d02c46004aa…`, the same hardware as the first run, and a
release pack with ADR-092. The run took three attempts on one staging stack. Teardown was
verified empty after the third, and the harness registration is resolved.

1. **Attempt 1:** rollout passed (40 sessions). At 16:39 UTC the Mac lost its network, and
   tenants failed on `app suspend`. Every later workload waited 5 minutes on a forced browser
   sign-in and failed. Teardown also failed: every AWS call needed a credential refresh that
   could not reach the sign-in endpoint. **Nothing was deleted**, and the registration stayed
   open.
2. **Network back with a new public address.** The edge admits only the operator's /32, so
   the API was unreachable from the new one.
3. **Attempt 2:** `staging_suite.py --attach` resumed the stack still up. It moved the three
   operator rules to the new address with a targeted Terraform apply, so destroy still owns
   them. It skipped create and boot, and kept the registered deadline.

| Workload | Result | Measure or failure |
| --- | --- | --- |
| rollout | complete (attempt 1) | 40 sessions |
| tenants | failed twice | first the network loss; then the first attempt's image proof blocked a new one (`--proof-out` never overwrites) |
| webrtc-steady | complete | 12 browser sessions through TURN |
| webrtc-burst | complete | 6 at once |
| worker-kill | 1 check failed | lost worker released in 63 s, replacement ready in 87 s; **2 sessions admitted to the dead worker** 3 s after the kill, lost before connecting |
| gateway-restart | 1 check failed | **the load balancer kept routing to the killed gateway for about 6 s**: 5 upgrades got HTTP 502, and 2 admitted sessions were lost |
| controller-restart | 1 check failed | all 40 sessions served through the restart and the fleet stayed within its cap; the epoch check found one join line (harness, below) |
| postgres-restart | complete | RDS reboot with failover; every process survived and the app served again |
| turn-outage | complete | refused with 503 while down, served after |
| console | complete, no console | `/` returned 404: **the staging topology does not host the console**. Contract 11 passed and 8 failed, the same 8 owner-only reads as locally |
| team | failed | a stray Enter answered the second user's email prompt |

**CPU is not the limit.** Service hosts averaged 2 to 3.5% CPU, and the t2 credit balances
never fell below 36 and kept rising. RDS peaked at 10%. The 8 vCPU quota limits the fleet to
three workers, which is why burst admission p95 reached 26 s.

### Platform findings

1. **A session attempt that never connected is not retried.**
   - The gateway admits onto a worker that died seconds ago; detection took 63 s on EC2.
   - The client does not retry a WebSocket upgrade refused with 502 by a gateway that just
     died.
   - Both are safe to retry: no application data was exchanged. Locally the single edge
     proxy hid this.
2. **The staging deployment does not serve the console.** Locally Caddy serves `console/dist`
   on the API origin. AWS has no equivalent, so a production deploy would have no console.
3. **Gateway health checks take several seconds to remove a dead gateway.** A planned
   restart should deregister first.

### Harness findings

- It does not notice it is offline. It should wait for the network, not fail each workload.
- Teardown gives up after one credential failure. It should wait for the network and
  refreshed credentials, keeping the run registered until then.
- On staging the controller epoch check reads `tail -n 5000` through Systems Manager, whose
  output is capped (24 KB). The restart's join line was cut off; grep on the host instead.
- A resumed run must release the apps the interrupted attempt left holding workers. Two held
  2 of the 3 workers until they were suspended by hand.
- Interactive prompts read stray keypresses. Take the second user's email at launch.
- Fixed in this change: `--attach`; earlier proofs set aside; sign-in again only when the
  session is refused.

## Staging fixes built and verified locally, 2026-11-18

Every finding of the two staging runs above now has a fix on `main`, each with tests. Nothing
here ran on AWS; the next staging run needs the user's approval. Local evidence is unit tests,
PostgreSQL tests (`SEMA_TEST_PG`, the dev database) and the full Go race suite (25 packages,
pass), plus the Python harness tests and the offline Terraform tests.

| # | Fix | Commit | Local evidence |
| --- | --- | --- | --- |
| 1 | A never-connected session moves once to another replica ([ADR-093](../adr/0093-never-connected-session-reroute.md)) | `298b6e6` | proxy tests: moved on a refused dial, never on an app refusal, at most once, 502 without a session ID when nothing is free; PostgreSQL: slots, grant, handshake clock, refusals for connected, ended and resident sessions |
| 2 | A failed dial marks the replica suspect; the controller asks EC2 at once (ADR-093) | `298b6e6` | PostgreSQL: both gateways stop admitting, a probe chosen before the mark cannot readmit, a later pass clears it, marks age out after 30 s; a stopped or missing instance is settled lost, a running one is not, an inspection failure concludes nothing |
| 3 | Gateway `/readyz`, SIGTERM drain, ALB checks every 5 s ([ADR-094](../adr/0094-gateway-readiness-and-drain.md)) | `298b6e6` | stop order test (readiness fails, still serves, then refuses, waits for live sessions); the directory lease keeps renewing while draining; Terraform test pins `/readyz`, 5 s / 2 s / 2 and a 30 s deregistration delay |
| 4 | Clients retry a 502/503 that names no session ([ADR-095](../adr/0095-client-upgrade-retry.md)) | `2488f61` | reference client: fresh grant per try, at most 3 tries in 5 s, stops on a refusal that names a session; load driver and browser page count `edge_retries` |
| 5 | The API serves the console ([ADR-096](../adr/0096-console-served-by-the-api.md)) | `e4b78bd` | handler tests (headers, client routes, stale assets 404, traversal); the embedded bundle test with `-tags console`; the release pack builds it |
| 6 | List and revoke hosted sessions; operator revokes a subject ([ADR-097](../adr/0097-hosted-session-revocation.md)) | `56d237e` | PostgreSQL: own sessions only, 404 for others, revoke others, operator by subject or email; CLI `auth sessions` and `--device` |
| 7–12 | Harness: wait while offline and retry once, teardown until verified, attach releases leftovers and rechecks the address, host-side grep, launch-time email and explicit `done`, detailed monitoring and exact counts | `dfd65fe` | Python tests for each; Terraform tests pin monitoring on services and the relay; EC2 workers launch with it when the controller is told |

**Local edge parity (`d16b289`).** Caddy no longer retries a failed connection on the other
gateway or ejects one passively; it only checks `/readyz` like the ALB. That retry is why
gateway-restart passed locally while staging got 5 HTTP 502s. A comparison run
(`SEMA_LOCAL_NO_EDGE_RETRY=1`) turns the ADR-095 client retry off.

**Not yet run:** the local suite against the new edge (it needs a person at the terminal for
the masked Auth0 secret and browser sign-in):
1. `SEMA_LOCAL_NO_EDGE_RETRY=1 python3 infra/localstack/stack.py run --workload gateway-restart`
   should fail as staging did: upgrades refused with 502 while the edge still routes to the
   killed gateway.
2. `python3 infra/localstack/stack.py run --workload gateway-restart,worker-kill,controller-restart,console,team`
   with the fixes should pass.

**Residual risk.** After a kill (not a planned stop) the ALB needs up to two 5 s checks to
remove the gateway. A client's 3 retries in about 5 s each pick a gateway round robin, so a
session can still fail if every try lands on the dead one (about 1 in 16 per affected session
with two gateways). A planned restart loses none: readiness fails before the gateway refuses.

## Third staging run: stopped at role startup, 2026-11-19

Run `s5-20261119-0012-0f6b` (approved by the user for one rerun of tenants, worker-kill,
gateway-restart, controller-restart, team and console). Infrastructure and the worker image
passed; the controller host refused to start (`invalid role environment fields`). No workload
ran. **Teardown verified empty**; the registration is resolved.

**Cause:** fix 12 made `staging_boot.py` give the controller `SEMA_EC2_DETAILED_MONITORING`, but
the host bootstrap (`infra/staging/service-bootstrap.sh`) accepts only an exact list of
variables and did not name it. No offline test joined the two lists.

**Fix (`8113474`):** the bootstrap accepts the variable (value `1` only), and
`test_staging_boot_roles.py` runs `bootstrap_staging` against a fake AWS and requires every
role's stored environment to equal the bootstrap's list; it fails on the old script.

## Full local suite against the ALB-like edge: stopped by a full disk, 2026-11-19

Run `20261119-0057-2a77`, all 17 staging workloads, local stack with the ALB-like Caddy edge.
- **steady-reuse: complete** (deploy to ready 4.4 s, suspend to released 4.4 s). It is the
  first real use of the CLI's console sign-in (ADR-098): a real Auth0 sign-in in Chrome, the
  code approved on `/cli/authorize`, no local listener.
- **The other 16 failed at their first step**: `artifact upload` got HTTP 503 because MinIO
  refused every write (`XMinioStorageFull`, 507): the Mac had 4.1 GB free of 460 GB. This is
  the machine, not the platform, and says nothing about fixes 1–12.
- Teardown verified empty; the local job is settled.

Next: free disk space and run the suite again.

## Full local suite against the ALB-like edge: 17 of 17 complete, 2026-11-19

Run `20261119-0104-8a17`, after freeing disk space (10 GB free at the end). All 17 staging
workloads completed and teardown verified empty; the local job is settled.

- **gateway-restart** (a hard kill, behind an edge that no longer retries for the client):
  the edge refused 3 upgrades while it still routed to the dead gateway; **clients retried
  each one and all 32 sessions requested after the kill were served** (ADR-095). The 2
  sessions live on the killed gateway lost their connection, as any hard kill does. Staging
  saw 5 HTTP 502s here with no retry.
- **worker-kill:** the 2 sessions on the killed worker were lost; all 32 later sessions were
  served; the allocation was released and a replacement became ready.
- **controller-restart:** all 40 sessions served; the restarted controller joined a new epoch,
  found by grepping where the log lives.
- **postgres-restart**, **turn-outage**: every check passed.
- **console:** the API served the console at `/` and a client route (`200`, the same CSP and
  `X-Frame-Options: DENY` as before), `/v1/auth/session` without a session was `401` JSON,
  and the step ended on an explicit `done` after 130 s.
- **team:** every check passed except "quota: every session served, in arrival order". All 4
  sessions were served, each waiting about 4 s behind the previous one under a one-session
  quota. The first two were sent **38 microseconds apart** on two connections and the second
  was admitted first. That is a tie, not unfairness. The check now treats requests sent within
  250 ms of each other as simultaneous and still requires order for later ones; it passes on
  this run's data.
- Capacity workloads (steady, cold start, ramp, burst, churn, long sessions, rollout,
  tenants, WebRTC steady and burst): complete.

Not covered locally: the staging host bootstrap (now guarded by `test_staging_boot_roles.py`)
and AWS-only behaviour (EC2 timing, ALB health checks, the controller asking EC2 about a
suspect worker).

## Fourth staging run: the operator's network kept dropping, 2026-11-19

Run `s5-20261119-0143-85b1` (approved rerun; tenants, worker-kill, gateway-restart,
controller-restart, team, console). Staging came up; every workload failed with "could not
reach the organization API" while the Mac's network dropped repeatedly. Each workload first
waited for the connection (up to 22 s) and retried once, as built in fix 7; the network did
not hold. **Teardown verified empty on its second attempt** (fix 8); the registration is
resolved. The user paused staging tests until the network is reliable.
