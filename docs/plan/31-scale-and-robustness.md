# Plan 31 — Scale and robustness: a session platform that holds up at Modal's scale

## Completion status

- [ ] Implementation Done
- [ ] Environment Testing Done

Status — M0 measurement campaign completed December 14, with failures and blocked/invalid rows
retained in the [campaign log](../verification/m0-campaign-20261214.md). The first
[post-M0 remediation batch](../verification/post-m0-remediation-20261214.md) implements disk-backed
artifact verification, paged console usage and retained client/bootstrap corrections locally.
M1–M8 are not qualified by these results. Shared-host work has separate
[local evidence](../verification/shared-host-runtime-20261212.md), with hosted acceptance open.

**Customer-win focus, December14:** the user accepted the [bounded measured-win slice](customer-win-20261214.md)
and explicitly included Reality Quest. Finish the already identified admission/recovery checks,
then use the existing through-Semafore TTS method for the controlled component comparison and
Reality Quest for application acceptance. Further warm-host/provider wiring or architectural
work needs a selected-path requirement or a measured bottleneck. Existing safety and paid-review
gates remain; this does not turn local tests or raw engine results into a customer performance win.

**Ordering decision, December14:** the user brought the bounded **warm-host comparison**
forward into M3, before the GPU snapshot verdict. Compare a fresh VM per allocation with a
new allocation on an already enrolled same-organization host, using the existing runtime.
This advances measurement and its necessary wiring; broad M4 rollout, cross-organization
sharing and snapshot restore retain their separate gates. See
[M3's comparison contract](#early-warm-host-comparison-user-decision-december14).

**Next local slice, December 14.** The opt-in ordinary-grant SQL path now measures one warm
directory round trip, with mixed-mode quota/fairness, rollback, timeout and lost-commit reply
checks. P5 has separate attempt timing; gateway retries cover an8s local outage and controller
restart parses fleet epochs. [Evidence and explicit limits](../verification/post-m0-admission-20261214.md).
Go remains the default; hosted P8/recovery and full promotion gates remain open.

Direction agreed December 5 ("put all those in to Plan 31 and ADRs"); remediation work authorized
December 14. Every paid/hosted step retains fresh exact approval. Targets marked *proposed*
need agreement before the corresponding gate is judged.

ADRs written with this plan: [ADR-126](../adr/0126-worker-owned-slots-and-regional-cells.md)
(worker-owned slots and cells), [ADR-127](../adr/0127-gpu-snapshot-restore.md) (GPU snapshot
restore), [ADR-128](../adr/0128-gpu-health-and-host-quarantine.md) (GPU health and quarantine),
[ADR-129](../adr/0129-overload-protects-admitted-sessions.md) (overload policy),
[ADR-130](../adr/0130-ready-means-streamable.md) (ready means streamable) and
[ADR-131](../adr/0131-shared-worker-hosts-and-isolation.md) (shared hosts and isolation).

## 1. Where we compete

Modal is built around functions and requests. Its advantage at scale is GPU supply, capital and a
large pool shared by many customers. We will not out-procure that. Semafore wins on **long-lived
realtime sessions**:

- a session stays pinned to one replica for its whole life;
- media transport (WebRTC/TURN) and reconnection to the same session;
- conversation context that matches what the user actually heard;
- cost per useful session-minute.

This plan makes that wedge robust at scale. It does not chase general batch compute, training,
request-response functions, matching Modal's GPU supply, or a container runtime of our own.

## 2. What the evidence says today

**December 14 M0 update.** Echo and LLM concurrency curves passed at 1/2/4/8. One hour of
cadenced LLM service passed at c=1 (723 completions) and c=8 (5,784); the two-hour CPU platform
soak passed 7,200 sessions with flat resources. These are repeated short streams, not a
continuous one-hour voice session. Three GPU cold starts reached admittable in 106.6 s median,
with 93.9 s median before the agent challenge. In final L2 at capacity 16, burst/P6 passed;
admission P8 failed (26.7/153.5 ms p50/p99), post-failover grant issuance failed 8/52 and
post-gateway-kill admission failed 1/52. P5's 6.3 s includes capacity queueing and needs a
separate attempt-level measure. Haru was blocked by artifact preparation ENOSPC, the team
journey used the wrong identity, and controller restart lacked a completed harness rerun.
[Primary campaign evidence](../verification/m0-campaign-20261214.md).

The table below retains the earlier baseline for comparison; it does not supersede those results.

| Area | Measured | Source |
|---|---|---|
| Warm TTFT overhead vs raw vLLM | 0.29 ms p50, 10.2 ms p99 (`serving_check=local`, L40S, concurrency 1, 110 pairs) | [Phase 2b](../verification/bench-phase2b-20261128.md) |
| Admission stages in-region | admission 10.9 ms + fence 6.4 ms p50; misses Plan 25 P8 (p50 <5 ms, p99 <15 ms) | Phase 2b |
| Echo recycle, hang-up → next admitted | 10.5 s p50; `device_baseline` 4.46 s is a regression of +2.5 s, cause unverified | Phase 2b |
| vLLM recycle | 65.4 s p50; vLLM startup 56.9 s (`--enforce-eager`); two unexplained ~2x outliers | Phase 2b |
| Deploy to ready | 164–282 s and 208 s, single samples; first weight upload ~22 min from a laptop | [Plan 28](28-deployment-recycle-economics.md) |
| Long-running stability | the one-hour GPU soak failed at ~23 min (1,383 s); cause unresolved | [attempt 6](../verification/gpu-attempt-06.md) |
| GPU concurrency | every GPU number is at concurrency 1 | Phase 2b |
| Faults (CPU pilot) | controller restart 0/40 lost but admission wait p50 30.7 s; worker kill and gateway restart 2/40 dropped; PostgreSQL failover 4/40 connect errors | [pilot](../verification/semafore-pilot-20261202.md) |
| Bursts (CPU pilot) | 40–68 s waits, set by new VMs booting (controller launch p50 45 s) | pilot |
| Admission spikes | untested; Plan 25 L2 has never run | [Plan 25](25-production-admission.md) |

Architecture facts this plan changes:
- Every admission is a PostgreSQL row-lock transaction (`pkg/directory/appdir/sessions.go`), and a
  waiting session is a waiter row. PostgreSQL is the single point of failure for new sessions.
- The controller fails over through its fenced lease (`fleet_run.go`); scaling pauses meanwhile.
- One dedicated VM per allocation; the agent drives `docker pull` / `docker create` (runc).
- ADR-117's worker-local serving check is built, but `--serving-check` defaults to `directory`.

## 3. Metrics and gates

Every change is judged on these. "Current" comes from §2. A gate is passed only by a hosted
measurement at the concurrency it claims, with sample counts and failed attempts kept.

| Metric | Current | Target | Kind |
|---|---|---|---|
| **North star:** useful session-minutes per GPU-hour | not measured | reported per app and capacity setting | Plan 28 |
| Warm waste: idle GPU-hours / all GPU-hours | not measured | reported; chosen per app from cost-vs-wait curves | Plan 28 R3 |
| Warm TTFT overhead p99 | 10.2 ms at c=1 | ≤15 ms at target load | proposed |
| Admission stage, in-region | M0 26.7/153.5 ms p50/p99 at capacity 16 | p50 <5 ms, p99 <15 ms | Plan 25 P8 |
| Admission with PostgreSQL down (warm capacity) | fails | keeps admitting within leases | proposed (M5) |
| GPU release check (`device_baseline`) | 4.46 s | ≤0.5 s | proposed |
| vLLM-class recycle, hang-up → admittable | 65.4 s p50 | ≤10 s p50 if the snapshot spike passes | proposed |
| Cold start on a warm host | not measured | p95 ≤30 s for a 7–8B voice model | proposed |
| First weight delivery | ~22 min from a laptop | no laptop path; regional cache | Plan 28 D2/D3 |
| Continuous output | M0: 1 h cadenced LLM service at c=1/8; continuous voice open | 1 h, then 8 h, at declared concurrency | proposed |
| Concurrency | M0 echo/LLM through c=8; voice blocked | per app, the highest concurrency meeting its response targets | proposed |
| Burst | M0 160/160 served at tested L2 shape; P6 pass | 10× burst: admitted sessions keep cadence; new ones refused with reasons | Plan 25 P6 |
| Gateway restart | 2/40 dropped | 0 dropped with drain | proposed |
| Controller restart | admission p50 30.7 s | no admission impact for warm capacity | proposed |
| Bad GPU | not detected | out of service before a second bad session | proposed |
| Provider loss | not handled | new sessions placed elsewhere within a stated time | proposed |
| Bill vs provider invoice | not reconciled | stated gap, every line attributed or listed | Plan 28 §5 |

## 4. Order of development

The order follows one rule: **stabilize and measure before decentralizing.** Decentralizing a
scheduler for workloads that have not survived an hour at concurrency 1 optimizes the wrong layer.

| Milestone | Theme | Depends on |
|---|---|---|
| M0 | Measure the breaking points | — |
| M1 | Long-running stability and GPU health | M0 soak |
| M2 | Overload policy and graceful platform restarts | M0 L2 |
| M3 | Cold start: early warm-host comparison, ready-means-streamable, weights, snapshot spike | Selected-path M1 safety; comparison does not wait for snapshot verdict |
| M4 | Shared hosts, warm host pool and isolation | M3 qualification; early comparison is carved out below, broader rollout retains its gates |
| M5 | Decentralized admission: worker-owned slots, quota leases, cells | M0 L2, M2 |
| M6 | Capacity supply and the edge | M4, M5 |
| M7 | Business-grade operation: billing, SLOs, customer visibility, safe rollouts | runs alongside from M2 |
| M8 | Large models across several GPUs | M4 |

M1, M2 and M7's local parts can run in parallel. M5 starts only after L2 shows where the central
path breaks; Plan 25's single-function admission still lands first and stays the fallback path.
The early M3 warm-host comparison runs alongside that reliability work once its selected
execution path is safe. It does not wait for or implement snapshot restore, a custom
filesystem or a replacement runtime. ADR138/Plan35 supply the existing host boundary.

**Engine track ([Plan 33](33-realtime-engines.md), [ADR-136](../adr/0136-first-party-realtime-engines.md),
agreed 2026-12-08).** First-party realtime engines run alongside M0–M3, in their own repository,
and do not change this order. They ship as ordinary black-box apps, so nothing here becomes
model-specific. Touch points: once Plan 33 E1 passes, the engine image is a voice workload for
the M1 soak and M3 cold-start lanes; Plan 33 E4 (warm-up, snapshot-safe startup) depends on M3's
ADR-130 and ADR-127 work; the through-Semafore benchmark arm (Plan 33 E0b) runs on an M0 stack.

### M0 — Measure the breaking points

**Campaign complete December 14; acceptance gaps remain.** See the result above and the
[post-M0 work/evidence contract](../verification/post-m0-remediation-20261214.md). The preparation
notes below are dated historical setup, not a claim that the campaign is still waiting to run.
Useful session-minutes/GPU-hour, warm waste and provider-invoice economics are still unqualified.
The immediate sequence is artifact delivery, central admission/recovery and customer visibility,
then hosted voice/longer-soak proof. This does not enable M5 by default.

**2026-12-08 local preparation update:** [Plans 24–28 build/proof order](pre-m0-backlog.md).
The freeze now reads `plan31_m0: true` from its config, carries it into the hashed suite
packet and gives H100 M0 invocations four hours. M0 bootstrap enables per-session Server-Timing
automatically; `inputs.benchmark` is no longer necessary just for timings. M0 row selection
refuses a legacy packet and execution requires `--keep`. Standard JSON/Markdown reports retain
hop distributions and coverage; L2 P8 refuses incomplete admission timing. Hosted proof is open.

**D6 preparation, 2026-12-08:** M0 also requires an explicit `topology.database` connection
budget alongside the non-burstable class. Bootstrap and each attached row verify actual
provider and per-service PostgreSQL settings before load. See the
[config and local evidence](../verification/plan25-d6-20261208.md). Rebuild and freshly freeze;
an old packet without this contract is refused for M0.

No new design. Fold these into the next combined paid campaign (Plan 28 §7), one release:

1. **Soak:** a continuous hour of cadenced model output at concurrency 1, then at the declared
   concurrency. Preserve the failure evidence (attempt 6 lost its final probe report).
2. **Concurrency curve:** for the echo, vLLM and one voice workload, 1/2/4/8 sessions per GPU
   where the app declares it, with TTFT, cadence and success at each step.
3. **Plan 25 L2:** non-burstable RDS, P1–P8, saturation ramp, 10× burst, in-load RDS failover and
   gateway kill.
4. **GPU cold start by step** (ADR-109 already records it): VM boot, enrollment, image, weights,
   engine start, health, gateway probe, each with p50/p95 and counts.
5. **Local, before the campaign:** the ADR-117 offline tests for rules 1–6, then flip
   `--serving-check` to `local` (its paid comparison already passed in Phase 2b).

Exit — every §3 row marked "not measured" or "untested" has a hosted number or a recorded
reason it could not be measured.

**Preparation status (2026-12-06, offline only; nothing hosted has run).** The user chose one
non-burstable RDS stack, one H100 in Stockholm, Haru-4B for voice (Moshi as fallback) and the
local serving check. M0 extends the existing pilot suite instead of adding a runner:
`staging_suite.ROWS["m0"]` is the original 18-workload pilot matrix plus every M0 measurement,
split into rows run in order on one kept stack: the first with `--run --keep` creates it, each
later one with `--attach --keep` reuses it with a fresh window. Splitting changes only which
invocation runs a workload, never what runs or for how long. An M0 packet (`plan31_m0: true`)
may run four hours per invocation instead of an H100's usual two (user 2026-12-06), so the
platform soak keeps its full two hours:

| Row | Workloads | M0 item |
| --- | --- | --- |
| `m0-pilot-a`, `m0-pilot-b` | the original pilot matrix (`STAGING`), in two halves | regression |
| `m0-admission` | R4 (CM-01..09) and `p25-l2` | 3 |
| `m0-resilience` | `rs-05-analytics-outage`, `rs-08-slow-reader` | regression |
| `m0-platform-soak` | `pl-12-soak`, the full two hours | regression |
| `m0-soak-1`, `m0-soak-declared` | `bench-llm-soak`, `m0-llm-soak-declared` (8) | 1 |
| `m0-gpu` | `m0-curve-echo`, `m0-curve-llm`, `m0-gpu-cold-start` | 2, 4 |
| `m0-voice` | `m0-curve-haru` | 2 |

- Soak evidence: the load client appends each finished session to `report.sessions.jsonl` as it
  ends; a soak that stops early writes `<observation>-progress.json` from it.
- `p25-l2`: ramp at C/4, C/2, C, 2C; 10x burst; RDS failover and gateway kill under load.
  Judged: P1 (capacity checks), P4 (lease counters do not grow), P5 (admission ≤ 2 s),
  P6 (every burst session served or typed-refused with Retry-After; RDS CPU peak ≤ 2x the
  capacity step), P7 (served after failover), P8 (admission stage p50 < 5 ms, p99 < 15 ms at C,
  from the gateway's Server-Timing). P2 and P3 keep their own workloads.
- `m0-gpu-cold-start`: three starts from zero workers, summarized per launch milestone and per
  replica cold-start phase from the directory's existing ledger (ADR-109).
- ADR-117: rule 5 got its refusal test, and `--serving-check` now defaults to `local`.
- Before any hosted M0 run: a fresh freeze with `plan31_m0: true`, `topology.database_class` (for example
  `db.m6i.large`), a current-agent H100 bake
  receipt (the M0 GPU rows refuse without one), and fresh cost approval. `m0-voice` also needs the
  Haru image built, digest-pinned and smoke-tested on an H100 (`apps/fixtures/haru-voice/README.md`).

### M1 — Long-running stability and GPU health

1. **Soak root cause.** Find why attempt 6 stopped. Add whatever evidence capture the M0 soak
   shows missing. Every abnormal session end needs a typed cause.
2. **GPU health** ([ADR-128](../adr/0128-gpu-health-and-host-quarantine.md)): NVML signals in the
   agent (Xid, ECC, throttling, retired pages, stuck contexts), automatic quarantine, a per-host
   record, and a release check that reads NVML directly instead of polling `nvidia-smi` three
   times per pass.
3. **Recycle tails.** Export per-pass baseline timing (Plan 28 R1), explain the +2.5–4.5 s
   regression and the two ~2x vLLM outliers.

Exit — soak passes 1 h then 8 h; `device_baseline` ≤0.5 s p50; every recycle above 1.5× p50 is
traced to a step; a fault-injected bad GPU is quarantined before its second session.

### M2 — Overload policy and graceful platform restarts

1. **Overload policy** ([ADR-129](../adr/0129-overload-protects-admitted-sessions.md)): admitted
   sessions are protected; new ones are shed with typed refusals; per-app and per-org rate
   limits at the gateway.
2. **Waiters in gateway memory.** Replace the waiter row per waiting session with in-memory
   queues and a per-app demand count pushed to the scaler each second. Database writes per
   admitted session ≤2.
3. **Gateway drain without drops.** A restarting gateway stops admitting, keeps relaying, and hands
   reconnects to a peer through resident reattach (ADR-077/078) before exiting.

Exit — 10× burst in L2 shape: admitted sessions keep cadence, refusals carry reasons and
`Retry-After`, database load stays flat; gateway restart drops 0 of 40.

### M3 — Cold start

**Product target, December15.** The user explicitly requested building toward Modal/Reactor-level
cold-start performance. This reopens the necessary M3 retained-host/cache/restore work as the
selected product path; it is no longer conditional on the TTS economics experiment alone.
Reality Quest remains the application acceptance case, and full idle/startup cost still counts.
No universal latency guarantee or new paid authorization is established.

Current primary-source readback (December15): [Modal's guide](https://modal.com/docs/guide/cold-start)
says containers boot in about one second, with application initialization still required;
[its GPU snapshot examples](https://modal.com/blog/gpu-mem-snapshots) report model-dependent
best cases such as Parakeet20→2s and Qwen2.5-0.5B45→5s, labelled P0, not p95 promises.
[Reactor's FAQ](https://docs.reactor.inc/resources/faq) describes GPU assignment as usually a
few seconds, with longer waits under saturation. These are different boundaries; neither
source establishes an unconditional sub-second arbitrary-model service promise.

Initial engineering targets below are **proposed**, not qualified customer SLOs:

| Start cohort | Build target and boundary |
|---|---|
| Already-loaded model on available capacity | Existing admission P8 <5ms p50/<15ms p99; first useful output compared with the matched direct engine. Label this warm service. |
| Fresh process, retained compatible GPU host, verified local image/weights | Aim for container boot p95≤1s and client request-to-first-useful-output p95≤5s on the first qualified single-GPU speech profile. Record model/bytes/quality/load and every failed/missed attempt. |
| Compatible pre-session CPU/GPU snapshot, cached locally | After ADR127's go/no-go, work toward sub-second added startup on profiles whose measured restore cost permits it. Keep the existing recycle qualification gate and report actual model-specific results. |
| Host/image/weight capacity miss | Retain provider provisioning/download/queue delay in the complete result. Report miss and refusal rates; do not relabel misses or count only successful cache hits. |

Build order remains bounded: (1) app-owned warm-up before admission, with a separate ledger
phase; (2) one production host bootstrap and independently verified enrollment profile to remove
the observed94s boot/enrollment interval on warm hits; (3) bounded, org-scoped verified image/weight
reuse on that host, preserving private allocation cleanup; (4) the existing snapshot feasibility
spike on one pinned engine/GPU; (5) matched useful-output comparison and Reality Quest acceptance.
A custom filesystem/runtime, cross-org packing and broad predictive scheduling are outside this
first path. The base tier still accepts ordinary containers; fast restore is a qualified capability.

Declare cache/process/snapshot state independently, bind exact image/model/GPU/runtime/secret
versions and measure client latency on one client clock. Reuse the existing startup ledger,
load records and Plan28 physical-cost reconciliation. Include idle GPU, load, restore, eviction,
failures and bursts; a fast conditional cache-hit percentile alone is insufficient for a public
promise. The retained minimum30 starts per A/B cohort is an initial comparison, not an SLA.

Start with the bounded warm-host comparison below, ahead of the snapshot go/no-go. Its purpose
is to isolate the largest measured M0 delay before choosing the next cold-start optimization.

1. **Ready means streamable** ([ADR-130](../adr/0130-ready-means-streamable.md)): an optional
   app-declared warm-up that must pass before a replica takes sessions, so a hot slot is
   genuinely hot.
2. **Weights:** finish Plan 28 D2/D3 — remote import and a regional content-addressed cache,
   parallel ranged reads onto local NVMe.
3. **GPU snapshot spike** ([ADR-127](../adr/0127-gpu-snapshot-restore.md), Plan 24 B5): desk
   study, then one time-boxed GPU spike (paid approval). Agent integration moves from the Docker
   CLI to containerd/runc directly, which checkpoint and restore need.
4. **Release check** from M1 removes ~4 s from every recycle.

Exit — snapshot go/no-go recorded with measured restore time, snapshot size and correctness on
vLLM plus one voice model; if go, vLLM recycle ≤10 s p50 in a hosted run.

#### Early warm-host comparison (user decision, December14)

**Trigger.** M0's three GPU-echo starts reached admittable at106.626s median; the median
provider-returned-to-enrollment-challenge interval was93.876s. That interval includes
boot/bootstrap/preflight, not instrumented pure OS boot. Container creation was54ms median.
Application startup was10.137s, bundling idle GPU sampling, Docker start, application/CUDA
initialization and health waiting. This small echo cohort is not a real-model cold-start
distribution. Preserve the [raw breakdown](../../dist/m0-run-20261213-c/m0-gpu-cold-start/cold-start-breakdown.json)
and [M0 failures](../verification/m0-campaign-20261214.md).

**Arms.** One organization, one qualified provider/placement and whole-GPU hardware profile,
using the existing ordinary container/spec path. Start with GPU echo to isolate platform
stages, then a fixed real-model fixture with useful-output checks. Both arms pin the same
provider/preset, GPU, image/model revision, driver/runtime, allocation resources, concurrency
and readiness policy:

- A: fresh provider VM and enrollment per allocation, as in the dedicated path.
- B: fresh allocation/model process on one retained, independently enrolled host. Prove the
  preceding allocation cleaned up before replacement; no provider create or host reenrollment
  may occur on a valid warm hit.

Do not compare a single-GPU Nebius VM with an eight-GPU Crusoe host and attribute the difference
to reuse. A selected profile needs its own independent observer, immutable boot-image proof
and launch/bootstrap qualification. Dedicated-provider enrollment is not automatically host
enrollment. The December12 Crusoe quota/stock/provenance record is dated, not a new capacity read.

**Existing implementation.** Reuse migrations0093–0095, `HostPoolProvider`, host/child
identities and API/client contracts, `shared-worker`/`pkg/sharedhost`, whole-UUID/resource
reservations, bounded starts, independent routes/artifacts/secrets, confirmed release,
host-loss fencing and physical exposure reporting from
[Plan35](35-provider-hosts-and-workload-allocations.md) and its
[implementation receipt](../verification/shared-host-runtime-20261212.md). These have local
PostgreSQL/race and fixture/compile evidence. Actual shared Linux containers/H100 execution
are unqualified. Common CLI/API files changed since that receipt; refresh exact-source checks
before enabling the candidate. Test counts are not completion.

**Remaining prerequisites, in order:**

1. A runnable local Linux two-allocation rehearsal through API/client/manager/runtime: actual
   container inspection, independent identities/routes/resources, cleanup and retained host
   authority. Add only prerequisites tied to this selected path's failures or safety contract.
   December14: the [weights-free CPU rehearsal](../verification/warm-host-linux-20261214.md)
   passes this first path on actual local Linux, including effective cgroups and authenticated
   release. Fixture host identity, empty artifact roots and no secret/GPU payloads retain their
   proof limits; provider/GPU qualification below remains open.
2. One real host bootstrap and independent identity/image/network observer wired into API
   startup. `EnableHostEnrollment` exists but production startup does not wire it. The CLI
   catalog constructs a warm-only provider. A reviewed, pre-provisioned enrolled host is
   sufficient for this first comparison; automatic cold-acquisition wiring is not a prerequisite.
   Provider verification cannot be replaced with an operator assertion.
3. Selected Linux filesystem/storage-quota, GPU/CDI, default-deny route, helper-limit, actual
   GPU process/memory release and host/agent restart qualification. Unsupported capabilities
   continue to refuse. Cross-org packing and MIG stay outside this comparison.
4. Reproducible A/B capture: request-to-useful-output and critical-path milestones, verified
   cache state, physical identities, host/allocation epochs, failures, bytes read, cleanup
   receipts and whole-host idle cost. Keep readiness/probing identical between arms. Split
   pre-enrollment and application-start intervals enough to explain the result; the50ms health
   retry is not a fixed ten-second startup wait.
5. Exact source/binaries, both bootstraps, configuration and costs frozen for review, then
   fresh exact approval before a paid bake or GPU/hosted comparison. Retain launched resources
   until the user requests teardown.

**Cache controls.** A warm host, cached bytes and a loaded model are separate states. The
shared runtime currently uses a private per-allocation artifact root and deletes it after
confirmed cleanup. Retaining the host alone does not prove weight reuse. Match/declare cache
conditions between arms to isolate boot removal; report baked-image differences if they cannot
be matched. Warm-byte reuse is a separate cohort, requiring a verified cache that survives
allocation retirement with authorization, active-use pins, disk bounds and eviction. Regional
import/cache remains Plan28 D2/D3 work. Never retain tenant writable state or disable cleanup
to manufacture a cache hit.

**Exit.** Keep all exploratory samples/failures and collect at least30 starts per selected
arm/cache cohort before treating a tail comparison as more than diagnostic. Show B's stable
host identity, fresh fenced allocations, confirmed release and correct useful output. Exercise
host-loss/stale-command faults with no premature reuse or hidden provider launch. Report
p50/p95/max, counts, observed saving, cache state and idle GPU cost. Faster health without
faster useful output is not a win; failure blocks promotion.

GPU echo or a smaller model cannot pass the7–8B voice p95≤30s target. This comparison does not
complete snapshots, broad M4 isolation/scheduling, dynamic pool sizing or regional warm supply.
Its result informs those choices and the snapshot spike. It is an accepted ordering change,
not paid-compute authorization.

### M4 — Shared hosts, warm host pool and isolation

[ADR-131](../adr/0131-shared-worker-hosts-and-isolation.md): an allocation becomes a container on
an enrolled host instead of a dedicated VM. That removes VM boot and enrollment from the session
path and lets snapshots be restored onto warm hosts. Tenants sharing a host need a stronger
sandbox (gVisor or Kata), GPU partitioning where it fits (MIG), noisy-neighbor limits and default-deny
egress (Plan 27). Size the warm host pool from Plan 28 R3 cost-vs-wait curves, not a fixed rule.

Exit — cold start on a warm host meets the §3 target; cross-tenant isolation tests run in CI; one
tenant's latency is measured while another runs at full load.

### M5 — Decentralized admission

[ADR-126](../adr/0126-worker-owned-slots-and-regional-cells.md), in three steps, each with its gate:

1. **Worker-owned slots.** The agent is the authority for its own free slots. Gateways keep a
   pushed cache of free slots, claim on the worker over the connection they already dial, and
   try a second candidate on refusal. Session rows reach PostgreSQL asynchronously through the
   outbox. Gate: with PostgreSQL stopped, warm admission continues and usage reconciles exactly
   once afterwards.
2. **Quota leases.** The control plane leases each gateway or cell a share of every org's limits.
   Gate: overshoot is bounded by the leased amount, never more.
3. **Regional cells.** Each region runs its own controller and placement state; the global plane
   keeps orgs, apps, revisions and billing. Gate: losing one region, or the home region, does
   not stop admission elsewhere.

### M6 — Capacity supply and the edge

1. **Supply:** more providers and regions behind ADR-104 adapters; automatic failover between
   placements; provider quota monitoring (the Nebius image quota of 5 and the Dec 4 permission
   denial were both found by hand); a reserved / on-demand / spot policy per placement.
2. **Edge:** TURN pools with health-based routing; client-chosen nearest edge (anycast or GeoDNS);
   resident reattach (ADR-077/078) proven on real networks.

Exit — losing a whole provider moves new sessions within a stated time; an edge or TURN failure
costs reconnects, not sessions.

### M7 — Business-grade operation

Runs alongside M2–M6.

1. **Billing:** price tables, provider invoice reconciliation, shared-cost allocation (Plan 28 §5).
2. **SLOs and on-call:** written targets from §3, error budgets, alerts, and a runbook for each
   fault the pilot exercised.
3. **Customer visibility:** moved to [Plan 32](32-replay-evals-observability.md) (2026-12-07):
   per-session timelines with cold start by step (ADR-109), live replay, simulated users and evals.
4. **Safe platform rollouts:** canary for gateways, agents and the controller with automatic
   rollback on SLO burn.

### M8 — Large models

Models spread across several GPUs or nodes (tensor or pipeline parallel), placed as one group:
all-or-nothing allocation, topology-aware placement (NVLink, same node, same fabric), group-level
recycle and health. World models and large voice models will need it. Needs its own ADR when
started.

## 5. Approvals and boundaries

- No paid AWS, Nebius or other provider run without fresh, exact approval. This plan grants none.
- No model-specific platform code; the black-box contract (ADR-056) holds. Integrated-tier
  features stay opt-in.
- Plan 28 owns the combined paid campaign; M0 adds windows to it rather than a second campaign.
- Plan 25 owns central admission hardening; ADR-126 builds on it and does not replace it until
  its own gates pass.

## 6. Decisions needed from the user

1. Agree the *proposed* targets in §3 before M0's results are judged.
2. Fresh approval for the M0 campaign windows (with Plan 28's).
3. Go/no-go on ADR-127 after the desk study, and approval for its GPU spike.
4. Whether M4 (shared hosts) ships before M5, or M5 first if L2 shows admission is the tighter
   limit. The default order above assumes M4 first.
