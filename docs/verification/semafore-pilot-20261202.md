# Semafore pilot-shaped run, 2026-12-02 (s5-20261202-1923-165c)

Real AWS stack in us-east-1 behind api.semafore.app and console.semafore.app: 2 gateways, controller,
API, relay, analytics, Multi-AZ RDS PostgreSQL 17 (db.t4g.medium), 2 CPU workers (t3.small).
CLI signed in through console.semafore.app (device code). Plan 84cf3b15f76c, status **partial**:
16 of 18 workloads passed. The stack was kept up after the run.

Times are milliseconds, p50 / p95. "Wait" is admission queue time; "first" is the first useful reply
after admission. Deploy is seconds from `sema-app deploy` to ready.

| Workload | Result | Sessions | Wait p50 / p95 | First reply p50 / p95 | Deploy s |
| --- | --- | --- | --- | --- | --- |
| steady-reuse | complete | 30, outcomes {'ok': 30} | 175 / 8,311 | 24 / 34 | 55.07 |
| cold-start | complete | 1, outcomes {'ok': 1} | 68,111 / 68,111 | 51 / 51 | 2.71 |
| ramp | complete | 24, outcomes {'ok': 22, 'generator_limited': 2} | 41,870 / 65,772 | 32 / 62 | 33.52 |
| burst | complete | 12, outcomes {'ok': 12} | 40,950 / 66,552 | 26 / 35 | 31.02 |
| churn | complete | 200, outcomes {'ok': 200} | 185 / 309 | 30 / 63 | 25.3 |
| long-sessions | complete | 8, outcomes {'ok': 8} | 538 / 546 | 36 / 38 | 24.55 |
| http-stream | failed | - | - | - | - |
| rollout | complete | 40, outcomes {'ok': 40} | 173 / 6,294 | 27 / 85 | 24.49 |
| tenants | complete | 16, outcomes {'ok': 16}; 15, outcomes {'ok': 15}; 15, outcomes {'ok': 15} | 65,181 / 121,899 | 25 / 39 | 20.14 |
| webrtc-steady | complete | 12, outcomes {'ok': 12} | 76 / 11,157 | 281 / 338 | 22.24 |
| webrtc-burst | complete | 6, outcomes {'ok': 6} | 22,242 / 35,154 | 257 / 406 | 24.34 |
| console | complete | 10, outcomes {'ok': 10} | 181 / 229 | 29 / 36 | 24.36 |
| team | failed | 4, outcomes {'refused': 4} | - | - | 24.63 |
| worker-kill | complete | 40, outcomes {'ok': 38, 'disconnected': 2} | 6,188 / 6,249 | 26 / 37 | 28.61 |
| gateway-restart | complete | 40, outcomes {'ok': 38, 'disconnected': 2} | 172 / 7,898 | 24 / 36 | 26.32 |
| controller-restart | complete | 40, outcomes {'ok': 40} | 30,720 / 39,838 | 43 / 117 | 22.79 |
| postgres-restart | complete | 40, outcomes {'ok': 36, 'connect_error': 4} | 220 / 2,996 | 27 / 54 | 24.35 |
| turn-outage | complete | 2, outcomes {'refused': 2}; 3, outcomes {'ok': 3} | 126 / 336 | 236 / 522 | 23.4 |

## Failures

- **http-stream**: `KeyError: 'http_stream'`. The release pack has no HTTP-streaming fixture
  (`staging_target.py` reads `plan["fixtures"]["http_stream"]`; the pack holds websocket and webrtc only).
  A harness packing gap; the product path was not exercised.
- **team**: the "second person" acted like the owner's own account: they could read the organization
  before joining, and redeeming the invitation sent to the second email returned 404, so every role
  check after it failed. Most likely the second browser profile reused the owner's sign-in (not yet
  confirmed by comparing subjects). The quota step was refused with HTTP 503
  for all 4 sessions; its cause is not yet checked.

## Reading the numbers

- Once a worker is warm, first reply is about 25-35 ms p50 for WebSocket and 260-280 ms for WebRTC.
- Admission waits of 40-68 s (cold-start, ramp, burst, tenants, controller-restart) are new CPU workers
  launching (controller launch p50 45 s). Warm capacity, not the gateway, sets the wait under bursts.
- Faults: a worker kill and a gateway restart each dropped 2 of 40 live sessions; a PostgreSQL failover
  gave 4 of 40 connect errors; a controller restart and a TURN outage lost none that were admitted.

Raw reports: `dist/semafore-pilot-20261202/work-2/<workload>/report.md` (not in git).

## Retained CPU pilot follow-up

`http-stream-01-ca` completed on the existing `us-east-1` stack at 6:40 p.m. ET. At concurrency
three, the load client received 12 reads on each of six successful requests, with 611–629 ms of
healthy streaming per request. All six usage records matched. The integrity read found zero open
sessions, held slots and duplicate provider owners. Suspension was acknowledged and the app's
allocation ledger emptied in 62.7 seconds. A separate EC2 read found zero instances in pending,
running, stopping or stopped state under the pilot's exact worker cluster tag. The stack stayed up.

The original HTTP failure and the `http-stream-01` local TLS setup interruption both remain in
`work-2/result.json`. The first setup stopped before a workload started. Its Python interpreter
had no default CA bundle, and the system bundle restored normal certificate verification. The
completed attempt used the original frozen CLI and Python image archive with a supplemental
weights-free fixture spec. SSM read the running API binary as `2e92a701…` and both gateways and
controller as `d00e5619…`. The original plan digest applies to the original freeze. The result's
`pilot_evidence.entries` carries the new fixture, runner and role digests for the attached attempt.
[Single pilot result](../../dist/semafore-pilot-20261202/work-2/result.json) ·
[Hosted stream and release observation](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/http-stream-01-ca/http-stream/observation.json).

The original run still records 16 of 18 complete. With the HTTP rerun, 17 of the original 18
workloads have a passing observation. The separate second-user identity and quota investigation
remains open.

`private-delivery-01` resumed a two-file upload after the first 49 bytes were committed. The
worker verified the full 99-byte bundle and produced the first metered reply in 21.919 seconds
from invocation. The unchanged upload was already complete. The harness then requested another
preparation job for the active, ready revision and received HTTP 409. The preparation endpoint
refuses to replace a finished job. This attempt did not measure an unchanged reply or changed
promotion. App release was verified in 62.9 seconds and the stack stayed up.
[Private delivery observation](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/private-delivery-01/prepared-delivery/observation.json).

## Full retained-stack rerun

`original-matrix-01` started at 6:52 p.m. ET with a 150-minute window under the operator's exact
approval. It uses the same 18 workload names and order as the baseline, with a new test organization
and attempt-specific app and image identities. The team case requires a distinct Auth0 subject. The
window includes the original fault injections, capped at two concurrent `t3.small` workers, and the
stack remains retained. The existing result is the destination for final statuses and metrics.
[Approved scope](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/original-matrix-01-review/scope.json).

## Plan 28 historical GPU comparisons

## Final CPU rerun analysis, December 3

The matrix completed all 18 workloads in approximately 69 minutes. Its recorded verdict is
partial, with 15 complete and three failed. The 518 client attempts comprise 510 OK outcomes,
four disconnects during injected faults, one generator-limited ramp attempt, one no-media
outcome during RDS failover and two expected TURN refusals. These mixed scenarios do not define
a production availability percentage. Every primary workload app had verified release.

| Metric | Original pilot | Completed rerun |
| --- | ---: | ---: |
| Steady admission p50 / p95 | 175 / 8,311 ms | 171 / 8,225 ms |
| Steady first useful output p50 / p95 | 24 / 34 ms | 25 / 38 ms |
| Cold-start admission | 68.11 s | 20.13 s |
| Ramp admission p95 | 65.77 s | 65.78 s |
| Burst admission p95 | 66.55 s | 60.87 s |
| Churn admission p95 | 309 ms | 262 ms |
| WebRTC steady first useful output p50 / p95 | 281 / 338 ms | 264 / 289 ms |
| Rollout completed sessions | 40 / 40 | 40 / 40 |
| Churn completed sessions | 200 / 200 | 200 / 200 |

The rerun median API-deploy-to-ready time was 22.3 seconds across 18 workloads, excluding
earlier image publication and upload. Suspension to confirmed app release had median 64.45
seconds and maximum 214.3 seconds. That includes provider release and polling and has a different
boundary from GPU replica recycle. Repeated measurements on a kept environment can have different
caches and worker state, so these changes do not establish an isolated optimization speedup.

Worker loss and gateway restart each disconnected two of 40 sessions. Both served all 32 sessions
requested after the fault. The lost worker allocation released in 121.9 seconds and replacement
readiness took 141.9 seconds. Controller restart served all 40 sessions, respected the two-worker
cap and restored its warm floor. Its admission p95 was 39.99 seconds. TURN correctly refused
both outage attempts and served all three after recovery.

RDS failover took 92.2 seconds to return available. All platform processes survived and integrity
ended at zero open sessions, held slots and duplicate live owners. Clients saw 39 OK sessions
and one session with no useful output. Usage matched all 40 client sessions, but also contained
unattributed session `70c9eae27d602e4fc74b7b852d609035`. Its complete observation records
`session_minutes` as `0`, equal admitted and ended timestamps and `end_reason` as `replica_lost`.
Reconciliation failed. This record does not establish an extra monetary charge or explain the
additional admission. The no-output session has a different ID.

Tenant load failed deploying helper app `tenantb`, before its traffic measurements. Team passed
all 26 identity, role, key, quota and audit checks, including four quota sessions served in order,
then failed deploying helper app `toarchive`. Both helpers returned HTTP 409. The earlier pilot
used those same names, while the rerun used new organizations. The runner isolated primary app
names but kept these two helpers fixed. The registry's global name ownership guard rejects
cross-organization reuse. This source-supported explanation still needs a fresh-name rerun for
tenant load and archive coverage.

The running API was `2e92a701…`, with controller and gateways at `d00e5619…`. These observations
belong to that mixed release. The separate private-delivery preparation conflict remains open.
This CPU fixture campaign leaves Plan 25 non-burstable RDS L2, Plan 27 private Nebius, and current
Plan 28 GPU recycle, capacity, soak and cost qualification open.

The saved teardown log records successful destruction of 147 Terraform resources. Continuation
state records the later scoped absence checks and a KMS key pending deletion. The workload result
retains its earlier kept-stack closeout, and teardown is recorded separately. The landing and
installer remain retained. This analysis used saved records without new provider calls.
[Completed attempt and original observations](../../dist/semafore-pilot-20261202/work-2/result.json) ·
[Teardown log](../../dist/semafore-pilot-20261202/teardown-manual.log).

## Historical GPU detail

These completed L40S measurements ran on separate stacks. Each case in the pilot result links its
source freeze, release, topology, observation and exact attempt, including the successful resumed
Phase 2 recycle case. Each TTFT row has 110 measured pairs after 10 warmups, with 128 tokens per
request at concurrency one. Recycle times are from hang-up to the next admission.

| Historical arm | Run | Paired TTFT overhead p50 / p95 / p99, ms | Proxied tokens/s p50 | Echo / vLLM recycle p50, s |
| --- | --- | ---: | ---: | ---: |
| Phase 2 | `s5-20261127-2004-39c4` | 60.57 / 87.18 / 106.27 | 110.01 | 8.0 / 61.3 |
| Phase 2b `directory` | `s5-20261128-1319-1094` | 15.78 / 23.14 / 47.02 | 111.30 | 10.52 / 65.4 |
| Phase 2b `local` | `s5-20261128-1605-1fd2` | 0.29 / 5.92 / 10.17 | 110.85 | 10.51 / 65.4 |

Phase 2 ran on `db.t4g.medium`. Both Phase 2b arms used `db.m6i.large`, two AWS Stockholm gateways,
an in-region driver, and the same Nebius Stockholm L40S preset `1gpu-8vcpu-32gb`. The recycle tails
included 111.9 s and 123.7 s vLLM waits, with 29 of 31 ready samples per arm. Those observations
predate the local reduction from four Docker inspections to one for the replacement checks, and
the release timing, counter and residue instrumentation. Hosted timing for those changes is pending.
[Phase 2](bench-phase2-20261127.md) · [Phase 2b](bench-phase2b-20261128.md) ·
[Replacement checks](plan28-recycle-inspection-20261129.md) · [Release measurements](plan28-measurements-20261129.md).

## GPU pilot follow-up requested December 3

Keep the original 18-workload matrix and the added Plan 25–28 and world-model measurements in the
same pilot result and report. Each hosted window retains its own exact freeze and raw receipts. The
original CPU stack was torn down. Use the existing staging suite or benchmark runner for each fresh
window, with the kept-stack and exact approval workflow, then index its receipts here.

| Question | Workload and control | Record |
| --- | --- | --- |
| Plan 25 admission under pressure | Reuse the pilot ramp, burst and RDS failover and the existing admission checks. Measure warm admission and pressure on CPU fixtures, two gateways and the non-burstable RDS topology. | Admission p50/p95/p99, DB transactions/s as waiters rise, typed overload and retry hints, lease renewals/fencing, single-use grants, slot/quota invariants and database failover recovery. Report against P1–P8 and identify which gates the selected run exercises. Phase 2b's concurrency-one benchmark supplies a warm reference. |
| Plan 26 reliability and time to useful output | Run `bench-llm`, `bench-recycle`, and `bench-llm-recycle` on the locally packaged pilot release `3990be9`. Compare to the measured Phase 2b L40S `local` arm. Match the Stockholm L40S preset, control-plane and DB topology, in-region driver, vLLM image and weights, worker-local serving check, and starting cache state. Keep 120 pairs with 10 warmups, 128 output tokens and concurrency one, and 31 sessions per recycle cohort. Reuse the pilot workload and fault definitions for queue, boot, rollout and replacement. | Paired first-token overhead, throughput, deploy to ready and first output, hang-up to readmission, GPU baseline and residue, queue time, worker-replacement time to fresh useful output, failed sessions and metering joins. Record p50/p95/p99 or max where sampled, with counts and timeouts. Record outcomes without a historical counterpart separately. |
| Plan 27 private worker path | On the same later release, pair the existing dial path with the private outbound link using the same hardware, app and client. Verify a worker with no public address or inbound route, working approved destinations and denied unapproved egress. | Inline hop timing and first output, link and enrollment recovery, connectivity/failure reasons, and the provider/network readbacks needed for an actual private-worker claim. |
| Semafore value for a world model | Use one compatible GPU for Skywork Matrix-Game 2.0 universal mode, and one app slot. Use the same container, weights, seed image, actions, encoder and client in a direct session and a Semafore session. Send forward and turn inputs after frames begin arriving. Run a second Semafore session after hang-up to observe clean recycle and fresh world state. | First decoded generated frame, input-to-first-affected-presented-frame, presented FPS and frame-gap percentiles, stalls/drops, and useful minutes. Join sessions to revisions and settled usage, and record GPU baseline and time to fresh output after hang-up. Record packaging effort and operator intervention. Compute cost per useful minute only with observed costs and a declared cadence criterion. |

Reuse the measured Phase 2b L40S baseline. A new Phase 2b bake would be needed only to create a
matched baseline on different hardware. Treat any different-GPU result as a separate observation.
Preserve the 18 original pilot workload definitions and CPU fixtures where they isolate product,
transport or control-plane behavior. Measure the world-model pair by matching the direct and
Semafore GPU, settings and fixed action trace.

**World-model readiness.** The upstream model card lists MIT-licensed weights. Its authors report
25 FPS on one H100. The published `inference_streaming.py` entry point reads input from the terminal
and runs a prepared action schedule. The pilot needs the model's chunk output and live action input
wired inside a customer-style app container. The existing Semafore session contract can carry this
traffic. Use a bidirectional WebSocket with a browser-decoded video stream first, so the same
application transport works for direct and proxied sessions. A recorded MP4 cannot serve as the
world-model result. The model package and pinned CUDA/codec runtime still need a runnable image and
smoke proof. The candidate pins source `51913b2bfa78a6d54de912b8348b1d318f4d36e2` and weights
snapshot `08c42d1a99e57e79df60a964bb815618cdf460f8`. The published checkpoint, VAE and vision
encoder total 11.76 GB before the tokenizer and runtime. This preflight read file metadata.
[Model card](https://huggingface.co/Skywork/Matrix-Game-2.0) · [Paper](https://arxiv.org/html/2508.13009v5) ·
[Pinned inference entry point](https://raw.githubusercontent.com/SkyworkAI/Matrix-Game/51913b2bfa78a6d54de912b8348b1d318f4d36e2/Matrix-Game-2/inference_streaming.py).

**Read-only launch preflight.** Nebius's December 3, 7:00 p.m. ET capacity snapshot was fresh. The
historical Stockholm L40S `1gpu-8vcpu-32gb` on-demand row returned `AVAILABILITY_LEVEL_LOW` with no
`available` count. Stockholm H100 `1gpu-16vcpu-200gb` returned `AVAILABILITY_LEVEL_HIGH` and
`available: 8` on each of four fabrics. These are advisory rows against a shared quota. They do not
reserve capacity. The complete project image inventory contained five `READY` images. The tenant's
`eu-north1` `compute.image.count` allowance reported `usage: "5"` and `limit: "5"`. The retained
H100 bake's agent SHA differs from both the Phase 2b and pilot artifacts, while the suite validates
the real-device receipt against the exact release agent. The user authorized removal of older,
unneeded images. Complete VM, disk and image listings for the tenant's nine projects showed no
dependents for `r7img-l40s-fix-42` and `r7img-r8-l40s-20261125-a`. Nebius confirmed both deletions.
Readback confirmed three retained images, including Phase 2b's L40S image and the older H100 image,
and `compute.image.count` usage of 3 against the limit of 5.
[Capacity advisor](https://docs.nebius.com/compute/virtual-machines/capacity-advisor) ·
[Quota management](https://docs.nebius.com/overview/quotas#change-quotas) ·
[Receipt validation](../../infra/validation/staging_w0.py).

On the later refresh at 7:15 p.m. ET, all eight single-L40S Stockholm presets reported low on-demand
availability with no positive available count. The 64 GiB single-L40S preset meets the upstream
Matrix-Game 2.0 documented host RAM requirement on paper. GPU fit, generation cadence and the
higher-memory placement still need verification. The existing fixture launcher pins the historical
32 GiB preset for L40S, so the world-model placement must use an explicitly supported profile.
[Matrix-Game requirements](https://github.com/SkyworkAI/Matrix-Game/tree/51913b2bfa78a6d54de912b8348b1d318f4d36e2/Matrix-Game-2).

The earlier L40S bake proposal targets `50b373f`. The consolidated pilot instead uses the
`3990be9` release for both the matched comparison and Plan 28 windows, so one new L40S bake serves
these windows on the historical placement. The current bake passed offline validation at
`a031712834a4f0946b84327891bbeb8aa2b25cec742b5c3e03c5860fb7be55d2`, preserving the historical
preset and both original vLLM and Speaches OCI pre-pulls.
[Consolidated L40S bake freeze](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/gpu-followup-20261203/l40s-bake-pilot.json).

| Archived H100 alternative | Frozen plan SHA-256 |
| --- | --- |
| Phase 2b release `5becb82` | `e9a66f2e217442485e07c7c6d2cdfb59c304c95626ba42bf83505a9231881bb9` |
| Pilot release `50b373f` | `c33fc219dac754489bf01af6f6c5458ea8714aa0cfc93b916c2682371faf144d` |

Each alternate plan pins 16 files and uses the same Stockholm H100 SXM preset, source image, project/subnet,
120 GiB disk, driver and runtime inputs, and a single vLLM image pre-pull. The previous L40S bake
proposal pre-pulled vLLM and Speaches. These two H100 bakes pre-pull vLLM alone for the selected
comparison, with a 4,200-second provisioning bound and a two-hour wall-clock ceiling per bake.
Both plans use one attempt. Run sequentially and retain one resulting image per successful bake.
The runner reconciles the temporary bake VM, disk and network resources. These freezes cover the
bakes. Hosted benchmark placement, raw control, driver and world model still require their own
reviewed run inputs. [Phase 2b bake freeze](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/gpu-followup-20261203/h100-bake-phase2b.json) ·
[Current bake freeze](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/gpu-followup-20261203/h100-bake-current.json).

The six historical GPU benchmark receipts and their two freezes matched the original pilot index.
The existing candidate pack and archived diffs matched their saved hashes, and the candidate's
recorded build inputs matched `50b373f`. It is an L40S pack. The older four-hour `bench_launch`
lane pins L40S. The focused bench and pilot evidence regression ran 21 passing tests locally.
Usable L40S capacity, the current bake, exact runtime inputs, model smoke, reviewed topology and
fresh launch approval are pending. Keep all environments for explicit owner-directed teardown.

### Plan 28 windows in this pilot

Reuse the [native campaign windows](../plan/28-deployment-recycle-economics.md#7-one-combined-paid-campaign).
The original pilot and the added windows share workload definitions where they overlap. A rerun can
serve multiple assertions when its workload, topology and measurements meet each assertion.

| Existing window | Pilot evidence to collect | Readiness |
| --- | --- | --- |
| `cpu-product-load` | Cold deploy, private-upload resume, unchanged preparation reuse, one changed bundle, public delivery, browser WebRTC, burst/ramp and rollout. Keep first useful output, verify reused bytes and release/session joins. | Existing adapter. Prepare a fresh common release and non-burstable CPU/TURN freeze. |
| `cpu-fault` | Worker loss, gateway and controller restart, RDS primary transition, post-fault useful output, usage settlement and cleanup. | Existing adapter. Freeze after steady measurements on the same release. Hosted Plan 25 D4 pressure and liveness evidence remains a separate assertion. |
| `comparison` and `recycle` | Retain the Phase 2b matched L40S workload first. Reuse its native paired and recycle results wherever the Plan 28 scope matches. The full comparison window also runs direct Echo and needs up to four GPUs under the existing dispatcher. | The matched current L40S bake validates offline. Hosted capacity, driver and raw controls are pending. |
| `capacity` | Run the existing paired warm-floor controls. Report wait, first useful output, refusals, warm hits and useful minutes for each floor. Tie worker, storage, network and control-plane cost to the observation window when records arrive. | Existing two-worker adapter. Freeze both arms and verify available GPU capacity. |
| `soak` | Run the existing cadenced real-model session workload for about an hour. Keep useful-output cadence, stalls, backlog, resource drift and successful reuse after the window. | Existing adapter. Freeze separately from destructive faults. |
| Private worker and world-model proof | Verify the Plan 27 private path and compare matched direct/proxied Matrix-Game 2.0 sessions. Keep the action-to-frame and playback metrics above. | Private placement requires live identity and egress evidence. Matrix-Game requires a runnable container and a direct GPU smoke. |

Evaluate reliability with observed outcomes, replacement and failover time, and reconciliation of
sessions, usage and release. Evaluate competitive performance against the same-hardware direct arm
and the historical Phase 2b baseline. Keep setup, cold and warm serving, injected faults, and retained
idle time separate. Cost per useful minute requires observed costs and completed useful minutes over
the same window. Keep unsupported or missing case evidence visible.

### Append a window to the original pilot

Use the existing campaign reporter with one `--window-result PLAN RESULT WORK` per compatible
Plan 28 window, plus `--pilot-result` pointing to the existing pilot JSON and `--pilot-attempt` naming
the import. For a regular native suite, use `--closeout-plan`, `--closeout-result`, and `--closeout-work`.
The existing `--model-plan`, `--model-result`, and `--model-work` mode independently recomputes the
supported model benchmark from client and usage receipts and can append through the same options.

```sh
python3 infra/localstack/plan28_campaign.py \
  --window-result "$window_plan" "$window_result" "$window_work" \
  --pilot-result dist/semafore-pilot-20261202/work-2/result.json \
  --pilot-attempt plan28-window-01
```

The importer appends the exact run and plan hashes, placement, case verdicts and measurements to
`pilot_evidence.entries`. It keeps the original observations and earlier attempt IDs. The closeout
recomputes client outcomes, queue and first-output distributions, and gateway timing where recorded.
It preserves runner benchmark, capacity, soak and rollout observations alongside usage and release
checks. A completed scoped measurement leaves broader assertions open until their validators pass.
Each window still requires its reviewed launch freeze and explicit approval.

### Customer signals and the next pilot tests

**Build direction.** Use voice to test whether bring-your-own-model teams can get a predictable
first useful response when model-ready slots fill. Every offered session should reach useful
output, get a refusal within the caller's budget, or have a recorded client deadline, cancellation
or caller-owned recovery outcome. Reuse bounded admission, revision pinning, warm-floor sizing,
drain and recycle, and timing that excludes media and credentials. Customers keep their model
pipeline, Pipecat or LiveKit integration, telephony and fallback policy inside their application
or caller. Semafore's contract remains a container and an app spec. Matrix-Game remains a separate
workload in this pilot.

Cloud Run already documents minimum instances and best-effort affinity for WebSockets. LiveKit
supports prewarming agent processes, and Pipecat Cloud documents configurable warm pools and
explicit refusal at its session cap. The question for Semafore is whether its model readiness,
bounded admission and recycle produce more useful sessions within the same warm budget.
[Cloud Run minimum instances](https://docs.cloud.google.com/run/docs/configuring/min-instances) ·
[Cloud Run WebSockets](https://docs.cloud.google.com/run/docs/triggering/websockets) ·
[LiveKit server options](https://docs.livekit.io/agents/server/options/) ·
[Pipecat Cloud scaling](https://docs.pipecat.ai/pipecat-cloud/fundamentals/scaling).

| Signal | What it informs |
| --- | --- |
| A FastAPI/Pipecat operator reports Cloud Run cold starts with a floor of three and up to five concurrent requests per instance. Their GKE tests report 5–10 seconds for pods and about a minute for nodes. A Vobiz/Pipecat builder asks for a warm WebSocket worker dispatcher and raises the cost of keeping ten agents warm. | Test demand beyond the warm floor. The Cloud Run operator prefers GCP, so establish provider flexibility before treating this as a pilot fit. [Cloud Run report](https://www.reddit.com/r/googlecloud/comments/1y9syw0/gke_vs_cloudrun_which_is_better_to_scale_a_voice/) · [Vobiz report](https://www.reddit.com/r/AI_Agents/comments/1v3fbcz/im_building_a_realtime_voice_ai_agent_using_vobiz/). |
| Mahimai Raja reports that a self-hosted LiveKit SIP job can be lost when every worker is full, with a Kubernetes replacement usually registering 1–2 minutes later in the public issue. The user also supplied a self-hosted sizing question with an anecdotal 8–10 CPU-bound calls per worker. | Count every offered attempt and exercise release before and after the caller deadline. Measure capacity for the exact app and hardware. The linked issue describes a specific self-hosted setup and has a referenced change, so it cannot establish broader LiveKit behavior. [LiveKit operator report](https://github.com/livekit/livekit/issues/4982). |
| A UK/EU e-commerce prototype estimates 5–20 calls/day, reports 12–15 seconds on a laptop, targets under two seconds and wants its own Whisper and TTS models. The user also supplied reports of Mama Desk reaching about 1.2 seconds after warming its models at boot and of Sarga choosing its own LiveKit for sensitive interview audio. | Treat sparse traffic as an idle-cost case, boot-time model warmup as a control and sensitive audio as a deployment constraint to qualify. The two-second target belongs to the prospect's use case. [E-commerce report](https://www.reddit.com/r/selfhosted/comments/1y2o67v/best_economical_gpu_cloud_for_realtime_voice_ai/). |
| DreamForge reports a budget-constrained 1.5B controllable world model. The LingBot-World 2.0 author reports 16 FPS on one RTX 5090 at 832×464 with batch size one. | Test interactive output and utilization on the selected app and hardware. These self-reported results describe other models and runtimes. [DreamForge](https://news.ycombinator.com/item?id=48661355) · [LingBot-World 2.0](https://news.ycombinator.com/item?id=49758853). |

Prioritize production or near-production voice teams that own a streaming model container, see
measurable overflow during bursts and can run on the pilot's placement. A useful design partner
can supply a redacted arrival trace, current warm-slot spend, a tolerable wait, a response-time
target and an existing overflow policy. Treat firm GCP, on-premises or audio custody requirements
as design conversations. The reports motivate experiments. Customer demand and purchase intent
remain unverified.

| Pilot test | Matched control and acceptance |
| --- | --- |
| Voice after idle and across normal turns | Pin one real streaming WebSocket voice app, model versions, decoding settings and consented or synthetic recordings with expected replies. Measure from offered session to client-playable first reply and from each recorded turn's end to client-playable reply. The client decodes audio and checks for non-silent speech and an expected reply on each scripted turn. Check first use after idle with the models preloaded in both arms. Report p50/p95 with raw samples and counts. |
| Voice overflow, drain and reuse | Compare Semafore with direct serving using a fixed warm pool. Hold the image, weights, quality settings, GPU type, initial ready slots, total GPU cap, starting cache, client location and offered trace constant. Fill all warm slots, then send arrivals with no explicit wait, with a slot freeing inside the wait budget, and with every slot held past the wait budget. Include client cancellation while waiting. Observe queue/refusal timing, drain, hang-up to readiness and fresh useful audio on the next session. Reuse Plan 27 private-path receipts when the selected voice placement qualifies, and Plan 28 capacity and usage measurements. |
| Interactive Matrix-Game | Use the direct and Semafore arms defined above. Compare a fixed action trace with a same-seed no-action control so the probe distinguishes action response from ordinary motion. Record time to first decoded generated frame, input to first affected displayed frame, presented cadence and stalls, and useful sessions per GPU-hour at a declared cadence threshold. Verify fresh state on the next session. The matched comparison measures the serving path and session lifecycle around the same inference stack. |

Declare the offer-to-output and turn budgets, output checks and workload trace before freezing
both arms. Track the share of all offered sessions that deliver useful output within budget and
the highest observed concurrency that meets the target. Report refusals, abandonments, timeouts,
setup failures and transport retries alongside successful-only latency distributions. Preserve
one terminal outcome per logical offer and record retries under it. Require zero unaccounted
offers, over-capacity admissions or duplicate live claims in the bounded replay. Join admitted
sessions to revision, usage and release. Report healthy session minutes per allocated GPU-hour
and idle-inclusive cost per useful minute when the cost and usage windows reconcile. The voice
hypothesis advances if Semafore serves more offers within the target at comparable observed
allocations, or meets the same target at lower idle-inclusive cost, with equivalent reply quality.
If neither result holds, use the recorded wait, model and recycle stages to identify what limited
the outcome before proposing platform changes.

**Current preparation gap.** ADR-090 and the gateway already support a caller-supplied wait
budget (`Sema-Max-Wait-Ms` or `sema_max_wait_ms`), typed capacity 503s with `Retry-After`, and
429 for a full queue. The plain WebSocket path holds the upgrade during the wait. The app or
caller owns any fallback. The paired capacity runner currently accepts only the WebSocket Echo
and GPU Echo fixtures, and its WebSocket probe matches text or binary prefixes. The Speaches
fixture proves transcription to text. The voice replay still needs one pinned end-to-end voice
container and a client that validates decoded audio, aligns each reply to its input turn, and
exports the offer and outcome receipts. Reuse the existing trace and receipt shape where it
fits. Matrix-Game still needs its runnable app image, an action-aware client and a direct GPU
smoke. This section specifies the tests for the existing pilot. Both workload packages and
their matched run freezes remain open, and no workload was run for this preparation.
[Admission contract](../adr/0090-capacity-aware-admission.md) ·
[Capacity runner](../../infra/localstack/capacity_execution.py) ·
[Local Echo rehearsal](plan28-capacity-execution-20261201.md) ·
[WebSocket probe](../../pkg/loadtest/workload.go) ·
[Speaches fixture](../../infra/localstack/gpu_workers.py).

### Pilot Dispatch fixture

Pilot Dispatch is a customer-style CPU container with a one-slot WebSocket dispatch hotline.
Callers select a route and then confirm it. The client verifies the actual PCM frames for
both turns, including the second reply's dependence on the first turn. It records session
and process identity, grant-to-upgrade and first-output timing, cadence and terminal outcomes.
The same 29 offered sessions cover warm service, short-deadline refusal, caller cancellation,
patient waiting, a 24-offer saturation burst and service after drain.

Use the fixture to exercise deploy/readiness, grant admission, streaming, one-slot saturation,
receipt settlement and restart-after-session in the existing pilot. Reuse it for staged rollout,
worker loss and private artifact delivery by attaching the corresponding native operator
receipts. The client receipt checks offered work and audio correctness. A passing replay plus
the independent platform receipts can substantiate the scoped admission and lifecycle claims.
Tone and state-machine results leave real speech, GPU, competitive queueing and production
economics claims open. The direct fixed slot refuses overflow immediately. A queueing
comparison needs a control with an equivalent wait policy.

The user approved local execution. Docker built the Linux amd64 image and the Mac client
replayed the same 29 offers directly against it and through a real local PostgreSQL, grant API,
gateway and agent. The direct path served two and refused 27. The managed path served three,
explicitly refused 25 and accounted for one caller cancellation. It reached 24 pending admissions
with one connected session. The three served sessions used distinct container generations and
matched three settled usage rows. The ledger showed zero overlapping claims and zero remaining
waiters. The two required inter-session restarts completed. Shutdown after the last session
interrupted its unnecessary next restart and removed the local container. An initial managed
attempt stopped before readiness because the test agent omitted its required reap callback.
The setup was corrected and the failed attempt remains in the evidence bundle.
[Fixture and evidence procedure](../../apps/fixtures/pilot-dispatch/README.md) ·
[Managed overflow receipt](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/pilot-dispatch-e2e-20261203/managed-overflow.json).

Default-on log regressions passed against local PostgreSQL 17.11. They verified scoped
worker and replica records, app output before any setting, redaction, purge and slow-reader
handling. The CLI follow and resume checks passed. The console built and passed 137 local
tests. Its hosted contract tests remain open.
[Log policy amendment](../adr/0067-diagnostics.md) ·
[Logs migration](../../infra/migrations/0090_default_app_logs.sql).

### Pilot Dispatch concurrency

The matched local CPU replay used two waves per tier and eight dispatch rounds per session.
Direct used one loopback server per slot. Managed used the same workload behind the real
grant API and gateway with preseeded ready loopback replicas. This separates steady concurrency
from the Docker restart and overflow case. Each arm served all 30 offers inside the declared
budgets, and the managed ledger settled its 30 sessions without overlapping claims on a replica.

| Simultaneous sessions and reply streams | Served per arm | First audio p95, direct / managed | Managed turn-to-audio p95 |
| ---: | ---: | ---: | ---: |
| 1 | 2 | 68.6 / 86.0 ms | 0.6 ms |
| 2 | 4 | 69.4 / 87.2 ms | 1.3 ms |
| 4 | 8 | 69.7 / 91.4 ms | 0.8 ms |
| 8 | 16 | 69.0 / 90.4 ms | 0.9 ms |

Eight was the highest tested local tier. The paid CPU proposal increases each tier to
twelve waves (180 total offers per arm) with matching warm-slot counts and reuse. Each
receipt captures counts and latency distributions, including arrival lateness and concurrent
reply streams. The qualification uses an offer-to-audio budget of 2,000 ms, turn-to-audio of
250 ms, maximum frame gap of 100 ms and at least 95% of all offers within those bounds.
Report infrastructure cost only from a matching observation window.

The refreshed Nebius Stockholm capacity advice for the historical L40S preset reported three
on-demand VMs at low availability, below the four GPUs used by the full matched window.
The H100 figure is advisory and represents different hardware from the historical L40S
baseline. The AWS MCP RDS check for the proposed `db.m6i.large` failed due to invalid or
expired credentials. Hosted CPU and GPU freezes, image publication, and exact paid approval
remain open. No hosted workload ran for this check.
[Nebius capacity advisor](https://docs.nebius.com/compute/virtual-machines/capacity-advisor) ·
[Capacity readback](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/pilot-dispatch-e2e-20261203/nebius-capacity-readback.json).

The original pilot index now carries the local results. The proposed paid workload inputs pin
the verified application OCI manifest, Linux service candidate with the bundled console, exact
trace bytes and app spec templates. A real registry destination and readback, capacity and
topology approval are needed for the launch freeze. The synthetic dispatch evidence applies
to this CPU fixture. The real speech and Matrix-Game workloads retain their separate proof gates.
[Local evaluation and hashes](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/pilot-dispatch-e2e-20261203/evaluation.json) ·
[Paid workload inputs](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/pilot-dispatch-e2e-20261203/paid-workload-inputs.json).

### Prepared under the launch hold

- The CPU and L40S packs were built locally from committed release `3990be9`. All 13 CPU and 43 GPU artifact hashes and the source pins verified. Both packs have identical Linux service binary, CLI, CA and ClickHouse artifacts. The L40S fixture specs and model bundle hashes match Phase 2b.
- The original CPU receipt replay found 518 distinct session IDs, with usage and release reconciled for 17 of 18 workload rows. The runner still marks `http-stream` and `team` failed in that original attempt. Later observations retain their own attempt records.
- AWS rejected the read-only preflight for `db.m6i.large` PostgreSQL 17 orderability and the EC2 quota because its credentials were invalid or expired. The refresh of Nebius L40S capacity did not execute because automatic approval review hit its usage limit. The previous capacity snapshot remains the available evidence.
- The pilot is held at preparation on the user's direction. The live CPU freezes require restored read access. The selected L40S bake needs refreshed capacity and launch inputs, and Matrix-Game needs a runnable image and direct smoke. No new hosted workload result is recorded.

[CPU release manifest](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/gpu-followup-20261203/plan28-cpu-release/release.json) ·
[L40S release manifest](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/gpu-followup-20261203/plan28-l40s-release/release.json) ·
[Single pilot result](../../dist/semafore-pilot-20261202/work-2/result.json).

### Stockholm H100 launch on December 4

The user approved the full H100 comparison and instructed us to run from the Codex
terminal. The first image-bake attempt stopped before cloud allocation because its local
Python was missing `cryptography`. The subsequent single-use attempt passed offline
validation with the same pinned runtime and started from a Python with the required
dependency. The Stockholm H100 builder stopped in provisioning because the upload kept
the filename `h100.json` while the guest expected `gpu-profile.json`. Cleanup verified
all temporary resources were gone. The launcher now uploads the pinned profile to the
expected guest filename. Thirteen local bake tests passed and the corrected single-use
plan validated offline. The user approved it and the retry ran in macOS Terminal.
The bake passed on a real H100. The host and container reported the same GPU UUID,
and the preflight matched the frozen worker binary and GPU profile. Cleanup verified
that the temporary VM, disk, security group and rules were removed. The qualified image
`computeimage-e00nzn13nf7sve9msd` was retained. The four-GPU comparison has yet to run.
Its launch plan still needs to bind the baked image, H100 fixture pack, two managed GPU
workers, direct Echo and vLLM controls and the Stockholm client.

[Bake inputs](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/gpu-followup-20261203/h100-pilot-bake-retry.json) ·
[Failed bake and cleanup receipt](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/gpu-followup-20261203/h100-pilot-bake-retry-work/result.json) ·
[Corrected bake inputs](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/gpu-followup-20261203/h100-pilot-bake-profile-fix.json) ·
[Successful bake and cleanup receipt](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/gpu-followup-20261203/h100-pilot-bake-profile-fix-work/result.json) ·
[Real H100 preflight](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/gpu-followup-20261203/h100-pilot-bake-profile-fix-work/preflight.json).

The user approved the four-H100 comparison in macOS Terminal. Preflight verified AWS
access and Stockholm placement, the baked release and model image proofs, and the
Nebius capacity advisory. The release readback grounds the comparison in `3990be9`,
including archived copies of the original source bytes changed since the bake.
Both direct H100 controls passed, and the native suite validated the final plan with
their exact endpoints and the pinned Stockholm load client. The managed run registered
and began applying infrastructure. Benchmark measurements are pending.
This comparison covers the matched Echo and vLLM paths. The separate hosted concurrency,
recycle, soak and newer worker-log checks retain their own acceptance criteria.
[Release source readback](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/gpu-followup-20261203/h100-stockholm-comparison/release-source-readback.json) ·
[Frozen comparison plan](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/gpu-followup-20261203/h100-stockholm-comparison/comparison-plan.json) ·
[Comparison terminal progress](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/gpu-followup-20261203/h100-stockholm-comparison/terminal-retry.log).

The first managed attempt stopped after role boot because the Mac's Docker engine hung
during Prometheus startup. A separate Docker engine probe timed out. The exact retained
comparison was relaunched with Prometheus 3.5.0 running directly on the Mac. The corrected
runner bounds observer startup and requires successful scrapes from every platform role
before load, plus complete scrape coverage and report sources for each measured window.
The checked upstream macOS binary and four-target loopback smoke passed. The relaunch
then stopped before the Stockholm client started because the frozen configuration reused
the retired `api.staging.tryproxima.xyz` hostname. Both terminal receipts retain their
interruptions and the cloud environment remained allocated.

The corrected Stockholm configuration uses `api.semafore.app`, `console.semafore.app`
and run-scoped `turn.semafore.app` in the verified public zone. A plan-only review found
changes to ACM, DNS, listeners and two IAM policies while preserving the AWS compute,
network and database resources. The reconfiguration still needs an exact reviewed apply
and endpoint, role and worker-enrollment verification before load can start.
[Correct Stockholm config](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/gpu-followup-20261203/h100-stockholm-comparison/config-semafore-app.json) ·
[Terraform action review](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/gpu-followup-20261203/h100-stockholm-comparison/retained-domain-review-actions.json).

The user authorized execution on the corrected domain. The native Terminal migration
stopped during its live Terraform review because refresh introduced replacement of the
retained TURN relay's Elastic IP association on `instance_id`. The apply did not start.
The launcher also changed the retained Terraform copy to create the new ACM certificate
before deleting the old one. The user requested a new Codex chat to continue, and all
three cloud registrations remain open with their launch processes stopped.

The successor claimed the retained registrations on December 4. EC2 readback
confirmed the original TURN instance, primary network interface, Elastic IP
allocation and association still matched. AWS returned the attached EIP as
`associate_public_ip_address=true`, while the first Terraform configuration
specified `false`. Terraform treated that difference as an instance replacement,
which also forced replacement of the association. A retained-stack override
ignores that one computed difference and guards the instance, allocation and
association against destruction during the endpoint migration. A refreshed saved
plan showed no actions on those three resources. The 14 resource actions are
limited to ACM, Route 53, the three existing listener certificates and the
run-scoped TURN DNS challenge policy. The current Stockholm RDS instance was
available as Multi-AZ `db.m6i.large`. Both direct H100 instances were running and
passed current TLS checks against their individually frozen CAs.

An Auth0 no-session probe accepted the new console callback and returned
`login_required` to the exact callback. The same-stack continuation requires a
verified endpoint and role receipt, an empty pre-load state, and a single
exclusive resume marker. It uses the original comparison schedule and mandatory
Prometheus checks. The plan review records no cloud application or load result.
[Refreshed plan review](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/gpu-followup-20261203/h100-stockholm-comparison/retained-domain-preserve-relay-review.json).

The canonical endpoint apply and live role rebind passed. Before measured
load, Prometheus confirmed healthy scrapes from the API, controller and both
gateways. The in-region AWS client was provisioned. Nebius returned
`PERMISSION_DENIED` when the launcher tried to add the exact AWS NAT `/32`
for TCP 8765 on the retained direct Echo group. Both direct-control groups
still had only their original rules. Nebius audit showed that the operator
was the same tenant user who had created the original TCP 8765 rule on that
group. The reason for the provider denial remains unconfirmed. The native
receipt contains no measured Echo or vLLM workloads.
[Native comparison receipt](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/gpu-followup-20261203/h100-stockholm-comparison/managed-work/result-resumed-183413.json).

The user then requested AWS teardown. The load-client and staging Terraform
states are empty. AWS readback confirmed removal of the run's instances,
volumes, networking, RDS instance and snapshots, registries, artifact bucket,
IAM roles and instance profiles, runtime parameters, log groups, load
balancers, pilot DNS records and ACM certificate. The AWS-managed database
credential is gone. The staging KMS key is disabled and scheduled for
deletion on December 11 at 1:42 p.m. ET. The shared domain and its landing and
installer records are still present. The separate Nebius resources remain
retained.
[AWS teardown verification](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/gpu-followup-20261203/h100-stockholm-comparison/aws-teardown-verification.json).

### Voice and live world-model preparation for the next run

On December 4 the user asked to prepare both workloads and hold their live execution until
the current H100 comparison finishes. Both candidates use the same image, weights, GPU class,
starting state and in-region client in the direct and Semafore arms.

| Workload | Prepared | Remaining before live measurement |
| --- | --- | --- |
| Appointment Voice with NVIDIA PersonaPlex | The existing desk, voice container recipe and H100 app template are present. The appointment race, cancellation, persistent bookings and simulated session-grant and audio exchange test passed. Two synthetic 24 kHz mono speech clips and the exact upstream file hashes are recorded. | The existing Hugging Face authentication received HTTP 401 on the pinned gated weights. Build and publish the voice image, fill the image digest and extracted file manifest, and wire the replay to the voice codec. Verify an intelligible two-turn conversation on a direct H100 before the matched run. |
| Matrix-Game 2.0 interactive video | Pinned universal-mode source and weights, with an original 640 × 352 starting image, a forward-and-turn trace and a neutral same-seed control. The published entry point receives its seed image through terminal input and supplies preset actions to inference. | Pin the CUDA/codec build, connect live actions and generated video chunks to a WebSocket, and build the client that measures presented frames. Run a direct GPU smoke before matching it through Semafore. |

The voice run checks playable replies, first audio after idle, turn response latency,
booking correctness, warm-slot saturation and recovery after recycle. Report p50 and p95
with counts and the highest measured concurrency meeting the declared response budgets.
The world-model test checks first generated frame, input-to-affected-frame latency, frame
cadence and stalls, and fresh state after recycle. Require client-decoded output before
counting a successful attempt. Neither candidate has a live result from this preparation.

[Voice and world-model input record](../../dist/semafore-pilot-20261202/work-2/pilot-attempts/voice-world-prep-20261204/inputs.json) ·
[Appointment Voice package](../../apps/appointment-voice/README.md) ·
[NVIDIA PersonaPlex weights](https://huggingface.co/nvidia/personaplex-7b-v1/tree/fdaf4090a61cb315c138a1faee287ffd6c716309) ·
[Skywork Matrix-Game inference](https://raw.githubusercontent.com/SkyworkAI/Matrix-Game/51913b2bfa78a6d54de912b8348b1d318f4d36e2/Matrix-Game-2/inference_streaming.py).

## Remaining qualification for Plans 28, 27 and 25

| Scope | Evidence and next gate |
| --- | --- |
| Plan 28 current matched GPU comparison | The current L40S release rebuild verified the historical L40S app specs and model bundle hashes. The locally validated bake proposal pins one L40S for up to two hours and the same source image and runtime OCI digests. The latest saved Nebius readback shows `compute.image.count` usage 3 against limit 5 in `eu-north1`. Schedulable L40S capacity, exact-diff review and fresh approval remain open. |
| Plan 28 GPU recycle, capacity and soak | Pending. Run on the selected GPU placement with one release across the scoped windows. Collect hang-up to re-admission, release phases and residue for the 31-session recycle cohorts, warm-floor admission and capacity economics, and a continuous hour of cadenced model output. Pricing and invoice reconciliation remain open. |
| Plan 28 hosted CPU delivery and identity | A fresh CPU stack is needed for the remaining delivery and identity assertions. Public import requires an allowed source on the deployed API. The console and load observations above belong to the earlier topology. The second-user test needs a verified distinct login. |
| Plan 27 private Nebius worker | Local outbound-link and isolation fixtures are available. Hosted proof requires the approved worker IAM and destination policy, no public worker address or ingress, the dial-out topology with gateway server certificates, and allowed/denied destination, epoch and release receipts. The original hosted pilot used EC2 CPU workers. |
| Plan 25 admission L2 | The original pilot used `db.t4g.medium`, PostgreSQL 17.12 Multi-AZ. Existing pilot ramp, burst and fault results qualify their observed workload only. L2 requires the non-burstable stack, P1–P8, saturation ramp and 10× burst, in-load RDS failover and gateway kill, and the admission stage limits of p50 <5 ms and p99 <15 ms. The hosted D4 boundary stays open. |

[Plan 28](../plan/28-deployment-recycle-economics.md) · [Plan 27](../plan/27-private-worker-networking.md) ·
[Plan 25](../plan/25-production-admission.md) · [Local D4 proof](plan25-d4-idle-20261202.md).
