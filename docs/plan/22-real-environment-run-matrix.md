# Plan 22 real-environment run matrix

Proposed 2026-11-21. This turns the test discussion into concrete, repeatable rows for a real
AWS/Nebius environment. It complements the local suite
([testing-18](../plan/testing-18.md)) and the Plan 20 harness; it does not replace them. Nothing
here authorizes a paid run: each packet is frozen, reviewed and approved separately, credentials
stay in the process environment, and a run that cannot reconcile its sources is a failed run.

## Vocabulary

- **Load profiles:** `steady` (fixed arrivals, fixed concurrency), `burst` (all admitted at
  once), `ramp` (arrivals rise), `churn` (open/close cycles), `soak` (hours at steady load).
- **Faults:** the project switches (`SEMA_LOCAL_WORKER_FAULTS`, simulated cloud for dry runs) or
  the staging suite's fault stages (worker kill, gateway restart, controller restart, PostgreSQL
  restart, ClickHouse outage).
- **Sources:** client report, Prometheus, ClickHouse, PostgreSQL (truth), console/API, provider.
- **Gates:** `INV` (an invariant: zero violations), `REC` (reconciliation: sources equal),
  `OBS` (distribution recorded; pass/fail target frozen in the packet), `MOAT` (comparative
  claim, needs its own approved comparison packet).

## Metrics and sources

| Metric | Source | Use |
|---|---|---|
| Admission p50/p95, queue wait, refusal reasons | client + gateway metrics | load behavior |
| Warm-pool hit rate, ready/idle/busy, slots | controller metrics + ledger | capacity and waste |
| Cold start by step, intent→admittable | directory timelines | A2/A4 evidence |
| First output, first answer, turn p50/p95, worst gap | gateway measures + client | A4 reconciliation |
| Session minutes, end reasons, exactly-once usage | PostgreSQL `app_usage` | truth |
| Events and log delivery latency, gaps/duplicates | outbox, stream, client | A1/A3/A6 |
| ClickHouse counts vs PostgreSQL | both stores | A1 reconciliation |
| GPU util/memory/temp/power, GPU-hours | agent samples | B2/CORE-02c |
| Billed vs serving vs idle warm, cost/minute | cost read + invoice | A5 |
| Provider intent/refusal/termination, leaks | ledger + provider describe | B1/B4/C1 |
| 5xx/error rate per hop, lease/reconcile | metrics | operations |
| Cross-org read refusal | API | tenancy |

## A. Concurrency and admission

| ID | Case | Load/fault | Gate |
|---|---|---|---|
| CM-01 | N sessions against fewer slots | `burst` 2× capacity | INV: no session above capacity; REC: usage = admitted-connected |
| CM-02 | Two gateways race for one freed slot | `steady` with one slot, two gateways | INV: one owner, one session, no duplicate |
| CM-03 | Waiter fairness | old waiter + new arrival on free slot | INV: oldest waiter admitted |
| CM-04 | Queue wait and refusals | `ramp` past capacity | OBS: queue p50/p95, refusal reasons |
| CM-05 | Multi-org competition | two orgs, one shared fleet | INV: per-org limits and fairness |
| CM-06 | Concurrent create/refusal | burst of starts | INV: one intent per worker, zero duplicates |
| CM-07 | Concurrent lifecycle | drain/replace during admissions | INV: drain admits none; replace starts first |
| CM-08 | Concurrent writers | two shippers, two stream readers | INV: no duplicate events/usage |
| CM-09 | Churn | `churn` 30 min | OBS: heap/goroutines/FDs stable |

## B. Post-serving lifecycle

| ID | Case | What is proved | Gate |
|---|---|---|---|
| PL-01 | End reasons | each reason settles once, correct end event | INV + REC |
| PL-02 | Idle warm | worker re-admits, cost becomes idle warm | INV: warm floor holds |
| PL-03 | Recycle filesystem | next session starts from a fresh container | INV: no previous-session files |
| PL-04 | Recycle memory | process RSS/GPU memory return to baseline | OBS: bounded drift across 20 recycles |
| PL-05 | Secret tmpfs | removed after session; next start re-delivers | INV: absent, no logs |
| PL-06 | Resident reconnect | drop within window; same worker/generation | INV: no state loss; OBS: reconnect time |
| PL-07 | Reconnect after gateway restart | resume through another gateway | INV: no gap/duplicate |
| PL-08 | Pause/resume/suspend | warmth kept; drain before stop | INV: admission and stop ordering |
| PL-09 | Drain with last session | ends after last session | INV: no cut, no early release |
| PL-10 | Replace under load | new worker admittable first | INV: ordering |
| PL-11 | Failure after serving | worker/gateway kill, DB failover | INV: typed end reason, cleanup, usage once |
| PL-12 | Soak | 2 h steady churn | OBS: memory, table/outbox growth, drift |

## C. Resilience and faults

| ID | Fault | Gate |
|---|---|---|
| RS-01 | Worker kill mid-session | typed loss/continuity per policy; cleanup confirmed |
| RS-02 | Gateway crash mid-session | session continuity or explicit loss; no duplicate owner |
| RS-03 | Controller restart | reconcile, no duplicate allocation, warm floor restored |
| RS-04 | PostgreSQL restart | leases settle, no duplicate usage, bounded outage |
| RS-05 | ClickHouse down 1 min | nothing lost, nothing blocked; counts equal after recovery |
| RS-06 | TURN/UDP loss or relay restart | WebRTC reconnect or typed failure |
| RS-07 | Lost/ambiguous provider create | one intent, unknown charged, no duplicate |
| RS-08 | Slow reader/flood | bounded queues, disconnect, loss marker |

## D. Multi-cloud and placement

| ID | Case | Gate |
|---|---|---|
| MC-01 | One revision allowed on AWS+Nebius | worker starts on the allowed placement |
| MC-02 | Capacity refusal on cheapest | next placement in one intent, no customer action |
| MC-03 | Revision limited to one provider | never lands elsewhere |
| MC-04 | Per-placement caps and cool-down | caps hold; return after cooldown |
| MC-05 | Artifact identity | worker runs the revision's exact digest; no foreign credentials |
| MC-06 | Two-cloud fleet | warm floors/pools observable; price from measured supply |

## E. GPU and worker

| ID | Case | Gate |
|---|---|---|
| GPU-01 | Preflight on L4/A10G | driver/toolkit/CDI exact device |
| GPU-02 | Session on GPU worker | first output/turn recorded; GPU utilisation |
| GPU-03 | Recycle baseline | GPU memory returns to baseline |
| GPU-04 | GPU load comparison | client vs gateway within stated error (A4) |

## F. Data correctness

| ID | Case | Gate |
|---|---|---|
| DC-01 | Usage reconciliation | client sessions/minutes = settled usage |
| DC-02 | ClickHouse counts | settled sessions/allocations equal exactly |
| DC-03 | Live event latency | state change visible < 2 s; resume no gaps |
| DC-04 | App log latency | line reaches follower < 2 s; no duplicates |
| DC-05 | Console reads | each number from its endpoint; cross-org 404 |
| DC-06 | Cost split | serving + idle warm = billed; invoice reconciled |

## G. Security and tenancy

| ID | Case | Gate |
|---|---|---|
| SE-01 | Cross-org read/write | 404/403, no data |
| SE-02 | Revoked key mid-session | new calls refused; live session policy explicit |
| SE-03 | Disabled secret version | no new epoch starts |
| SE-04 | Spoofed worker identity | enrollment refused |
| SE-05 | Replayed grant | single use |

## H. Operations and rollout

| ID | Case | Gate |
|---|---|---|
| OP-01 | Rolling promote with live sessions | old revision keeps sessions; new admissions move |
| OP-02 | Rollback | original exact revision; pinned sessions survive |
| OP-03 | Staged candidate failure | active keeps serving; typed failure |
| OP-04 | Teardown | zero leaked containers/volumes/instances |
| OP-05 | Wall clock and budget | recorded; within approved envelope |

## I. Moat experiments (separate approved packet)

| ID | Claim | Experiment | Gate |
|---|---|---|---|
| MO-01 | Model-neutral | two architecturally different apps + a third-party model, platform unchanged | same path, comparable cold start/latency |
| MO-02 | Cloud-neutral | same revision, forced refusal, fallback | one intent, no customer action |
| MO-03 | Fast/warm | warm hit rate and cold start by step under load | frozen targets |
| MO-04 | Resilient | kill/restart with live sessions | bounded loss/reconnect |
| MO-05 | Economics | cost per session-minute and idle warm vs invoice | reconciled |
| MO-06 | Auditable | frozen packet, claim, cleanup | zero leaks, hashes match |

## Run composition (order)

1. **R1 W0 smoke** — freeze, provision, role startup, enrollment, one session, settlement,
   teardown.
2. **R2 suite** — tenants, team, worker-kill, gateway-restart, controller-restart, console.
3. **R3 MVP data** — cold start, cost, budget alert, app output, console reads.
4. **R4 concurrency** — CM-01..09 against the frozen load profile.
5. **R5 resilience/soak** — RS-01..08, PL-12.
6. **R6 multi-cloud** — MC-01..06 once Nebius keys and the gateway-only group exist.
7. **R7 GPU** — GPU-01..04 on the approved AWS L4/A10G then Nebius L40S.
8. **R8 moat** — MO-01..06, only after R1–R7 and with its own approval.

Each run records: packet hash, images/digests, commit, environment, client report, Prometheus
snapshot, PostgreSQL and ClickHouse queries, console links, teardown proof, and a dated
verification report. A gate failure stops the run; no blind retry.

## R8 observation campaign, 2026-11-24 ET

The operator selected an observation window ahead of completing the R6 and R7
qualification gates. The campaign records raw timings, check results, failures,
blocked cases and teardown. The formal R8 comparative qualification still
follows the matrix order above.

Run the GPU lane first on the retained, qualified L40S, followed by the CPU
fleet lane. Each is a single hosted staging attempt with up to a $20 reservation
and a four-hour wall-clock ceiling including teardown. Continuation between lanes
requires verified teardown of the first. A verified workload release lets the
next independent workload proceed after a timing miss or blocked case. A release
failure, duplicate provider ownership or the run deadline stops affected work
for teardown. The 25 ms GPU-04 check stays visible as a reference result.

| Row | Executable observations | Evidence and limits |
|---|---|---|
| MO-01 Model-neutral | GPU Echo, Speaches STT, and streaming vLLM | Three pinned applications through the same platform workflow. Echo is the deterministic control. Capture exact artifacts, serving outcomes, and available timings per app. |
| MO-02 Cloud-neutral | CPU fleet fallback and provider-confined deploy | Capture the injected refusal, intent and alternate serving placement. Record a failed or unavailable alternate placement as observed. |
| MO-03 Fast/warm | Zero-warm cold start, prewarmed steady load, and GPU Echo matched timings | Record admission and output timing, launch milestones, warm-slot snapshot, settled usage and available resource samples. Keep client peer RTT distinct from the gateway relay interval. |
| MO-04 Resilient | Gateway restart and worker termination on the isolated CPU fleet | Record client outcomes before, during and after the fault, replacement timing, settlement and release. These cases exercise fault recovery, with resident reattachment qualification covered by its own fixture. |
| MO-05 Economics | CPU fleet cost attribution and each lane's workload reports | Record serving and idle estimates and settled session-minutes. Invoice reconciliation stays pending until provider billing is available. |
| MO-06 Auditable | Per-lane frozen plan, single-use approval, result and verified teardown | Join by packet hash and run ID. Include each scoped gateway rule change in the workload evidence. |

The campaign launcher uses the existing staging auth bridge and opens browser
sign-in when a lane first needs Auth0. It verifies cached Terraform initialization
before approval and checks the frozen GPU registry references before claiming
the GPU lane. `--check` validates both frozen packets. `--run both --approve-costs`
launches the two approved lanes in order and writes their joined summary.
[Campaign launcher](../../dist/r8-observation-20261124/launch-r8.sh).

### R7 observation to revisit after R8

R7's worker enrolled and became locally healthy before the gateway returned
`timeout`. The AWS gateway in `us-east-1` had no egress rule for the Nebius
L40S's public address in `eu-north1` on TCP 18443. The probe succeeded after
one exact worker /32 rule was added. That evidence explains the initial
readiness timeout. R8 reconciles exact destinations from run-owned Nebius
workers on the staging gateway security group and records those changes.

The cross-region gateway-to-worker leg can increase end-to-end latency. It is
part of both R7 timing intervals. The client's matched echo also includes its
trip to and from the gateway, while the gateway measured its relay interval.
The three client/gateway pairs were 136.224/98, 139.139/98 and 172.640/99 ms,
with client WebSocket peer RTTs of 35.732, 35.613 and 38.860 ms. The observations
do not isolate NAT, transit, or relay overhead. Preserve the raw values for the
post-R8 review and use the same endpoints and workload for any later baseline.
[R7 result](../../dist/r7-session-20261124-l40s-suite-retry/run-r7/result.json) ·
[Gateway probe](../../dist/r7-session-20261124-l40s-suite-retry/run-r7/gpu-echo/gateway-probe-status.json) ·
[Exact egress receipt](../../dist/r7-session-20261124-l40s-suite-retry/run-r7/gpu-echo/gateway-egress-apply.json).

## Mapping to Plan 22

- A1: DC-02, RS-05. A4: GPU-04, DC-03. A5: DC-06. A6: DC-04. B2: GPU-01..03. B3/B4: MC-01..05.
- B6: MC-02..06. C1: PL-09..10. D1: DC-05 and console browser checks.

## Non-goals and limits

- Absolute latency/cost targets are frozen per packet; this matrix records and reconciles, it
  does not invent thresholds.
- Comparative or competitor claims need MO approval and cannot be inferred from a single run.
- Local and simulated results remain labelled as such; only hosted client/platform/provider
  reconciliation counts as real-environment evidence.
