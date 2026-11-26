# Hosted staging runs R1–R8 and metric recovery plan

2026-11-25 ET. This review covers the Plan 22 hosted staging campaign, including
W0 and W1 precursors, R7 image and startup attempts, and the R8 observation
lanes. Earlier engine qualification campaigns have separate contracts. The
review uses saved receipts and the staging session log. It makes no new cloud
or billing observations. Times from separate runs are observations on their
respective builds, workloads, and routes.
[Run matrix](../plan/22-real-environment-run-matrix.md) ·
[Staging attempt log](../plan/testing-18.md#session-log).

## What the campaign measured

| Run | Hosted measurements and outcomes | Evidence gap |
|---|---|---|
| **R1 · W0** | `w0-20261121-1244-342a` passed all seven serving and evidence stages. One WebSocket and one WebRTC session each reconciled to usage and recycled their workers. Request-to-admission waits were 344 ms and 284 ms. First useful output after input was 40 ms and 420 ms, respectively. The raw receipt flagged an RDS snapshot pending deletion, and later direct checks verified cleanup. | Single-session smoke evidence. Use it as a preflight before the next changed release. Earlier quota, login, tooling, and enrollment failures are recorded in the attempt log. [W0 sessions](../plan/testing-18.md#session-log) |
| **R2 · CPU suite** | `s5-20261121-1409-81dd` reached all six workloads. Worker kill lost **2 of 32** after-fault sessions. Victim release took **58.3 s**, replacement readiness **80.2 s**. Gateway restart lost two sessions overall but passed its after-fault checks. Controller restart served 40/40. Team passed 29/29 checks and its report writer crashed. Console's live contract had 18 passes and eight denied organization reads. Teardown verified empty. | Attribution of after-fault admission, full console contract under the intended identity, and reconstructed team report. The aggregate `complete` label missed failures in this historical runner. [R2 receipt](../../dist/r2-session.1lq55l/run/result.json) · [W1 fault traces](local-suite-20261118.md) |
| **R3 · MVP data** | Two infrastructure attempts failed on temporary AWS credentials and then quota while earlier resources remained. The third, `s5-20261121-1656-0e9b`, passed the product checks. One cold launch reached admittable in **48.55 s** with **49.84 s** client queue wait. App output delivered **61 lines**, zero gaps or duplicates, **625 ms p95** and **638 ms max**. ClickHouse and PostgreSQL reconciled. The cost workload observed **2.0097 settled minutes**, **1,064 µUSD** estimated, and **529.43 µUSD/min** at the frozen price. | App-output rendering hit the scalar-step report bug, but its raw check data survived. Preserve that evidence offline. Actual provider bill and control-plane costs are outside the allocation estimate. [R3 receipt](../../dist/r3-session.59fpC6/run/result.json) · [R3 local fixes](local-r3-rehearsal-20261121.md) |
| **R4 · concurrency** | `s5-20261121-2001-b7fb` passed CM-01–08. CM-04 offered 24, served 13, and recorded **11 generator-limited**. Recomputing from the 13 admitted rows gives **21.94 s p50** and **30.12 s p95** queue wait. CM-09 delivered **2,400/2,400** over **1,804 s** with every usage join matched and no missing or duplicate rows in the client report. Queue p50/p95 were **106/178 ms**. | CM-04 cannot support a platform capacity verdict at the full offered load. CM-09's separate over-limit usage read returned HTTP 422 before the first/last heap, goroutine, and FD comparison. [R4 receipt](../../dist/r4-session.jtCYY7/run/result.json) · [CM-04 client report](../../dist/r4-session.jtCYY7/run/cm-04-ramp/load.json) · [CM-09 client report](../../dist/r4-session.jtCYY7/run/cm-09-churn/load.json) |
| **R5 · resilience and soak** | The first hosted RDS failover took about **40 s** at the provider, but the API failed to recover and **28/40** sessions failed at grant issuance. The bounded database-pool rerun passed RS-02, RS-03, RS-04, RS-05, RS-06 and RS-08. Worker kill again lost **2 of 32** after-fault sessions. The old one-hour process watchdog killed the two-hour soak twice; neither attempt retained a final load report. The local 30-minute soak settled **1,799** sessions with flat resource samples and backlogs ending at zero. | Hosted two-hour PL-12 resource and backlog trend, after-fault admission on AWS, and a demonstrated slow-reader cutoff if claimed. RS-07's intentional ambiguous create remains in simulated and provider regression tests. The hosted results here use the session log. [Hosted R5 attempts](../plan/testing-18.md#session-log) · [Load watchdog fix](local-load-budgets-20261122.md) · [Local rehearsal](local-r5-rehearsal-20261121.md) |
| **R6 · multi-cloud** | `s5-20261122-2030-94ab` served **4/4** in cheapest, **4/4** in forced fallback, and **9/9** in caps/cool-down. The refusal fell back to AWS, and the retry gap was **140 s**. MC-03/05 stopped at provider eligibility. MC-06 asked for three slots in a topology whose harness had clamped the spec to two. Later local rehearsal passed all six, with simulated Nebius and a real MinIO artifact copy. | Hosted Nebius-confined serving, digest-bound artifact identity, and a three-slot two-cloud warm floor. R8 reproduced the MC-03 message with the historical R6e pack. The old CPU pack lacks source provenance, so this does not establish a recurrence in the corrected current binary. [R6 hosted result](r6-result-20261122.md) · [MC-03/05/06 fixes](r6-mc-fixes-20261122.md) · [Local fleet rehearsal](local-r6-rehearsal-20261122.md) |
| **R7 · GPU qualification** | The successful L40S bake retained a real-device image with matching host and CDI identities. In `s5-20261125-0059-a4f9`, the worker enrolled and became ready after the exact gateway egress rule was added. Echo served **3/3**, GPU-01 and GPU-03 passed, and GPU-04 missed its **25 ms** reference on **3/3**. Raw differences were **38.22, 41.14 and 73.64 ms**. Teardown verified empty. | GPU-02 STT and HTTP LLM never ran. A comparable-boundary timing baseline is missing. The separate AWS GPU row remains open in the existing plan. [R7 receipt](../../dist/r7-session-20261124-l40s-suite-retry/run-r7/result.json) · [R7 cleanup](../../dist/r7-session-20261124-l40s-suite-retry/run-r7/result-resumed-014417.json) · [GPU scope](../plan/22-r7-plan.md) |
| **R8 · observations** | GPU lane served **3/3** Echo sessions with clean usage. GPU-01/03 passed, GPU-04 was recorded as a miss, and release lost organization API access. CPU lane observed **4/4** fallback sessions on one AWS intent with clean usage and one cold session: **58.25 s** intent-to-admittable, **60.91 s** client queue. MC-03's provider block was recorded and the lane continued, then steady-load readiness and release lost API access. Both provider inventories verified empty. | STT, LLM, warm steady load, gateway restart, worker kill, and the economics case were not reached. Run hashes, claims, and cleanup are recorded. Invoices remain pending. [R8 GPU receipt](../../dist/r8-observation-20261124/run-gpu/result.json) · [R8 CPU receipt](../../dist/r8-observation-20261124/run-cpu/result.json) · [Combined record](../../dist/r8-observation-20261124/observation-result.json) |

### What the GPU timing tells us

| Cohort | Sessions | Client matched-echo median | Gateway first-response median | Paired difference median | Worker intent to admittable |
|---|---:|---:|---:|---:|---:|
| R7 L40S, route corrected during the run | 3 | 139.14 ms | 98 ms | 41.14 ms | 991.58 s |
| R8 L40S, automatic scoped route | 3 | 143.52 ms | 100 ms | 43.52 ms | 107.85 s |

R7's startup measurement includes the wait for the live egress correction.
R8 reached admission without that intervention. In both cases the same worker
advanced generations 1→2→3→4. Its measured GPU memory reached 1,457 MiB during
each session and returned to 0 MiB after each recycle. These cohorts describe
successful deterministic Echo sessions. They give no model-serving tail
distribution.

Both latency timers include the AWS-to-Nebius leg. The client timer also
includes access to the gateway and client-side scheduling. In R8, the peer
ping took 106.93 ms for one session whose paired echo difference was 37.84 ms.
A separate peer ping cannot be subtracted as exact per-exchange overhead.
The transatlantic worker path can add absolute latency. These data do not
identify how much came from transit, NAT, relay processing, or client
conditions. Report the original GPU-04 comparisons alongside a controlled
direct-versus-proxied baseline with the same worker, payload, client location,
and load. Tag request/reply boundaries and keep raw samples. Record the existing
25 ms result for comparison during observation runs.
[Timing contract](../adr/0107-session-and-gpu-measurements.md) ·
[R7 gateway evidence](../../dist/r7-session-20261124-l40s-suite-retry/run-r7/gpu-echo/gateway-probe-status.json) ·
[R8 route receipt](../../dist/r8-observation-20261124/run-gpu/gpu-echo/worker-route.jsonl).

### Earlier attempts and fixes already verified

| Attempt group | Blocker and disposition |
|---|---|
| W0 and early W1 | Standard vCPU quota, temporary credentials, public TLS/device approval, Auth0 email verification, CLI argument drift, Docker availability, worker turnover, and edge faults appear as distinct failures in the attempt log. Later W0 served both transports, and W1 verified rollout, WebRTC load, and several restored roles. Keep the early post-kill admission and console observations as separate findings. [W0 attempts](../plan/testing-18.md#session-log) · [W1 observations](local-suite-20261118.md) |
| R7 early bake and fleet setup | SCP, driver/toolkit/CDI and launch setup failures preceded the first qualified bake. The subsequent fleet settings and registry reference failures preceded worker startup. Reuse the exact passing image receipt and fixture digest proofs. [Bake and fleet chronology](r7-preparation-and-bake-20261123.md) · [Image reference fix](r7-local-first-20261123.md) |
| R7 provider and bootstrap | Some warm-start failures had no ready replica and insufficient evidence. Later API evidence separated denied creates, interrupted asynchronous creates, scheduler capacity timeouts, worker exits, and the confirmed `/run` bootstrap invocation denial. The shell invocation, real L40S enrollment, and R8's automatic route have hosted proof on the selected L40S path. Carry forward operation IDs and live boot evidence. [IAM denial](r7-retry4-nebius-create-denied-20261123.md) · [Asynchronous create](r7-retry7-aborted-create-20261124.md) · [Capacity and bootstrap](r7-nebius-capacity-20261124.md) |
| R7 environment and access | Device approval, ACME finalize, Terraform provider install under disk exhaustion, and tenant image count prevented some attempts from serving. Cached provider init, image-quota headroom, and the reusable L40S image were exercised on later runs. Keep Auth0 approval and disk/Terraform checks in the preflight. The old DNS create failure has its own receipt; it produced no workload data. [Gate and night record](r7-run-gate-fix-20261124.md) · [Latest staging status](../context/STATUS.md) |

For historical cleanup, newer direct verification or resumed receipts take
precedence over initial `verified_empty: false` flags. The two latest R8
receipts, the latest R7 hosted suite, and the L40S bake are verified. Two older
R7 attempts, `s5-20261124-0932-66bd` and `s5-20261124-1321-e04f`, still lack
a matching verified-empty receipt in the inspected files. The first failed
during plugin installation and has no saved Terraform state in its archive.
The second has zero local state resources after a DNS create failure. The
later `s5-20261125-0049-df39` failed at provider install before plan/apply and
was reconciled locally as pre-apply. Record
this as a historical evidence gap and use exact run-tagged inventory readback
before another hosted freeze. The bookkeeping total is **$899.309999 reserved**,
including the two $20 R8 claims. Provider invoice reconciliation remains open.
[Reservation ledger](gpu-budget.json).

## Fixes and focused reruns

Proceed in this order. Each hosted window gets a fresh freeze and approval.
Keep service measurements and comparison misses advisory during observation,
and retain ownership, budget and verified release as operational controls.

| Order | Fix and offline test | Smallest hosted observation and data to recover |
|---|---|---|
| **1 · Shared R8 release and API reachability** | Preserve the CLI's existing safe user message and record a sanitized failure class (DNS, connect, TLS, deadline, or HTTP), request correlation and wall clock. Compare external operator access, ALB target health, and a scoped diagnostic from the staging API host. Record operator address changes using the existing authorized narrow rule path. Read-only release verification may resume within the existing run after a transport-only interruption. Confirm the app's suspension and settle only on authoritative ownership and provider evidence. Reproduce address movement, API unreachability, and lost release reads in tests. Checkpoint current workload data before release. | First run one short CPU lifecycle canary: deploy, serve, suspend, verify release, then deploy an independent second workload. Capture access-vs-service diagnosis and both workload receipts. If ownership cannot be established, tear down. The two R8 receipts' no-response errors did not identify the failing layer. |
| **2 · R2/R5 worker-kill and R2 console/team** | Use the earlier W1 stale-worker admission trace as a lead. Add a deterministic test for a new session selected after a worker dies and before its loss is reconciled. Verify the exact generation is fenced and no app data or duplicate usage can be emitted from a pre-connection reroute. Recover R2 team and R3 app-output reports from saved checks with the scalar-safe formatter. Compare R2's historical console identity, scopes and eight rejected endpoints with the current contract. | Reuse one two-gateway CPU window for RS-01 and the missing console contract. Record fault UTC, each request/admit/attach outcome, allocation and generation, release/replacement timings, and usage. Capture intended-owner and cross-org results. Repeat team or app-output only where a required observation is absent from the saved record. |
| **3 · R4 CM-04 and CM-09** | Recompute the existing admitted-sample latency and 2,400-session join offline. Set generator concurrency from offered traffic, expected hold time, and queue occupancy. Preserve `generator_limited` as a separate outcome. Exercise sliced usage reads above 1,000 sessions and persist the first/last metrics independently of the usage oracle. | Run the same 24-arrival ramp with an adequate generator and a CM-09-only churn window. Capture offered/started/admitted, queue distribution, exact usage, and per-role heap, goroutines and FDs at both boundaries. |
| **4 · R6 hosted Nebius evidence** | Freeze a CPU controller and worker image whose provenance includes the eligibility and fleet-capacity fixes. Check the image's baked runtime digest, placement capabilities, artifact copy, and intended cap before claiming. Preserve placement-specific refusal, cool-down, copy and gateway-route observations. | Run MC-03 and MC-05 on the allowed Nebius placement, then MC-06 when both placements are usable. Record exact revision/image/artifact digests, confirmed serving placement, matched sessions, and three-slot cap/ready snapshots. Reuse the existing successful AWS fallback evidence. |
| **5 · R7/R8 model and timing observations** | Reuse the qualified L40S image, automatic exact routes and independently verified fixture digests. Capture startup phases and session receipts before release. Rehearse STT and LLM clients against pinned fixtures offline. Prepare paired same-worker direct/proxied Echo evidence under the existing mutual TLS and network boundary. | With the release canary passed, run STT and HTTP LLM as independent cases. Capture exact-device samples tied to the worker, first transcript/chunk, nonempty output, incremental chunk timestamps, usage and release. Keep any paired Echo timing miss in the record and continue after verified release. Keep AWS GPU and cross-region comparisons in separate, explicitly approved packets. |
| **6 · R5 long soak and R8 fault/economics gaps** | Dry-run the sample writer and finalizer past the former watchdog threshold using an accelerated clock or a fake generator, and verify incremental snapshots survive interruption. Keep the controlled fault timestamps and planned load fixed. Make the invoice join an independent post-run step. | Run PL-12 by itself for the two-hour observation. Use the CPU fault window to fill R8 gateway/worker outcomes after the access fix. Save periodic heap, goroutines, FDs, backlog and usage slices. Capture warm hits over offered eligible attempts, serving/idle estimates, settled useful minutes and the later billing reconciliation. Report RS-08 cutoff only if a disconnect and resume cursor are actually observed. |

One evidence record per attempt should carry the frozen plan and artifact
hashes, case, provider and regions, UTC phase timestamps, expected and
observed sample counts, typed failures, raw metric paths, and the cleanup
receipt. Save censored measurements as missing with a reason. Preserve any
samples captured before a case blocks. Compare cohort distributions only once
the generator and observation boundaries match.

## Locally implemented follow-up

- **R8 access and release.** The staging CLI emits opt-in, sanitized request
  failure receipts with UTC, classification, and available server correlation
  IDs. Staging compares the public request, ALB target health, and API-host
  loopback and can reconcile the existing operator IPv4 rules during a
  transport interruption. The harness sends suspension once and resumes
  status reads within the release budget. Both app state and its complete,
  empty allocation ledger must confirm release before the next workload.
  The controller's release state includes provider reconciliation. Final
  teardown still checks provider inventories independently. A missing deploy
  response or unverified release stops the suite for teardown. Each workload
  writes an atomic observation receipt before report collection and release.
  The two-workload `release-canary` uses independent CPU apps and verifies one
  serving session and its usage per app. The CLI and controller were rebuilt
  locally together with matching source and artifact pins. The hosted canary
  needs a fresh freeze and approval. [Canary release manifest](../../dist/staging-release-canary-20261125/assets/release.json).
- **R2 and R3 receipt recovery.** The R2 team journey's 29/29 saved checks
  include four quota sessions served in arrival order with waits of
  323, 4,497, 4,321, and 4,327 ms, no capacity retries, and a 31.3 s archive
  completion. R3 app output passed 6/6 checks, first appeared after 58.0 s,
  and preserved 61 lines, zero duplicate or missing lines, and 625/638 ms
  p95/max. Both reports hit the same obsolete scalar-step formatter failure.
  The report writer retains client results when an auxiliary metrics read
  fails. The R2 console harness now records service-key scope restrictions
  separately from signed-in owner CLI checks. The complete human browser
  contract still needs hosted evidence. [R2 receipt](../../dist/r2-session.1lq55l/run/result.json) · [R3 receipt](../../dist/r3-session.59fpC6/run/result.json).
- **R2 and R5 worker loss.** The two R2 failures were client attempts 8
  and 9. Both had an admission and successful WebSocket upgrade. Both
  joined to replica `s5-20261121-1409-81dd-dc19486e7790fa7c-e1-r1` and
  disconnected within 0.34 s of upgrading. Attempt 8 received one echo.
  The run's after-fault bucket used the time the kill was requested, and the
  receipt lacks the time the VM stopped serving. Existing pre-connection
  reroute and generation fencing remain applicable to never-connected
  sessions. The next fault run records kill request and acknowledgement
  timestamps, victim generations, and failed client attempts joined to
  usage. [R2 fault client report](../../dist/r2-session.1lq55l/run/worker-kill/load.json).
- **R4 and R5 sampling.** The old CM-04 queue percentiles included zero
  values for arrivals the generator never started. The 24-arrival rerun
  allows 24 client requests to be in flight and reports offered, started, and
  admitted counts separately. CM-09 captures first and last process windows
  before the usage read and requires both samples for a stability verdict.
  The saved CM-09 client report already verifies the 2,400 joins. The
  full-window service report has CPU and RSS and the missing boundary
  comparison needs a rerun. PL-12 saves process and backlog samples every
  five minutes after its first window, with a final snapshot on load exit.
  RS-08 records the cursor where a reader paused, any reconnect, and the first
  event observed on a resumed stream. [Saved CM-09 report](../../dist/r4-session.jtCYY7/run/cm-09-churn/report.json).
- **R6 and GPU observations.** The CPU rebuild reused the digest-verified
  fixture data and built both executables from the current sources. A
  matching Nebius CPU worker image and hosted placement verification remain
  open. GPU Echo preserves raw data when a comparison sample is missing.
  STT and HTTP LLM retain partial client output, session identifiers, and
  available timings across probe or settlement failures. Hosted model and
  matched direct/proxied timings still need a fresh packet.

Local verification passed 664 Python staging and validation tests with seven
skips, the Go CLI, gateway and GPU fixture tests, ten PostgreSQL-backed
release and generation-fencing cases, and 105 console tests. The console's
26 live API checks require a hosted test identity and were skipped. Local
release regressions cover lost suspension responses, interrupted status reads,
an operator address change, delayed cleanup, incomplete release evidence,
and preserving metrics after client or usage failures.
