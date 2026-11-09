# 12 — Scoped roadmap: from one proven model to a first pilot

Adopted 2026-11-08 at the user's request ("scope the tasks … so we don't drift"). It sequences the
remaining base-tier work from [plan 11](11-black-box-app-platform.md) and
[ADR-056](../adr/0056-black-box-realtime-app-contract.md). It does not change the vision or
gates in [PRODUCT_VISION](../context/PRODUCT_VISION.md).

## Where we are (2026-11-08)

**Proven:** one real model onboarded as a black box.
- Qwen3-Omni ran in vLLM-Omni's own image, set up with only an app spec.
- On 2×H100 it served two voice sessions through our gateway.
- It restarted to a clean GPU baseline between them, metered both sessions and cleaned up.
- See the [B5 result](../verification/app-launcher-preflight.md#b5-rerun-result-2026-11-08-pass-base-tier-serving-and-restart-reuse).

**Subsequent evidence, 2026-11-08:** S2 crash recovery passes on local CPU processes; the S3
customer deploy surface is built. Moshi attempt 2 passes the second-stack/full-duplex technical
check on one H100: two sessions, restart/baseline guards, two usage records and cleanup. See the
[result](../verification/s3-moshi-result-20261108b.md). S3 remains active pending outsider onboarding.

**Not proven:**
- independent customer onboarding from the quickstart;
- a control plane spanning machines;
- GPU autoscaling;
- any pilot.

## Rules that keep us from drifting

1. **One active task.** Only the task marked `ACTIVE` below is worked on. Since 2026-11-08 the
   order is S2, then S3 (which carries S1's check), S4 and S5. The user approved working down this
   list, so each task starts once the previous one has its evidence. Every GPU run still needs its
   own approval.
2. **Every task has a card:** what to build, what to prove, what is out of scope, its budget and its
   stop rule. Done means the proof exists as an evidence file, not "the code is written".
3. **Out-of-scope findings are logged, not fixed.** They go under the task's "Found" list in
   `TASKS.md` and wait for their own task.
4. **Stop rule for GPU work:**
   - at most two GPU runs per task;
   - after a failed run, report first, then fix once;
   - after a second failure, stop and review scope with the user instead of patching again.
5. **No engine or model patches in base-tier tasks.** If a model needs one to run, that is a finding
   about the contract, not a task.
6. **Opt-in tier work is parked:** packing (Gate B), resume (Gate C) and MiniCPM-o Gate A. It
   restarts only by explicit user decision, after the base tier has a pilot.

## Execution breakdown for continuation

The [2026-11-08 task scope and Claude handover companion](13-execution-handover-20261108.md)
breaks remaining S3, S4 and S5 work into bounded cards with dependencies, acceptance evidence,
budgets and stop rules. It does not start S4, approve new GPU work or waive independent onboarding.

## The tasks, in order

### S1 — Second stack, full-duplex, through the gateway `FOLDED INTO S3`

- **Build:**
  - an app spec, and nothing else, for a realtime model from a non-vLLM stack that is natively
    full-duplex;
  - a probe that sends audio while it receives audio.
  - The candidate is Kyutai Moshi, which has its own WebSocket server. The first step checks
    image, license and pins on CPU, and a different model is chosen if it fails.
- **Prove** (one GPU run):
  - the container serves through the unchanged gateway;
  - input and output audio overlap in one session;
  - one automatic restart returns the GPU to its idle baseline;
  - a second fresh session works;
  - two usage records are written and cleanup is confirmed.
- **Proving it closes B5 and shows two things:**
  - "any container" is not shaped around Qwen;
  - the gateway carries duplex traffic.
- **Out of scope:** latency and quality targets, packing, resume, and any changes to the model's
  server.
- **Budget:** CPU prepare plus one single-GPU run, with an envelope of $10 or less, approved before
  launch.
- **Stop rule:** if the platform contract itself needs to change, for example the spec cannot
  express the model, stop and decide with the user.
- **2026-11-08 user decision:** S2 goes first, then the tasks in order. This check is not a
  separate milestone. It runs as S3's proof, where an outsider onboards a second-stack model from
  the quickstart. Its purpose is to test generality, not to shape the spec around a model.

### S2 — Durable control plane, crash-safe (CPU only) `DONE 2026-11-08`

- **Build:**
  - Move the session directory from memory to Postgres, reusing the existing epoch ledger
    (`PgLedger`, ADR-002 and ADR-005).
  - Agents register and send heartbeats.
  - The gateway admits sessions against the durable directory.
  - On restart, the platform reconciles three things:
    - live containers against recorded replicas, reaping orphans;
    - open sessions, ended with an explicit reason;
    - usage records that were mid-write.
- **Prove** with chaos tests on the Docker echo app, run as two agent processes plus one gateway:
  - kill the gateway mid-session;
  - kill an agent mid-session;
  - kill Postgres briefly;
  - restart everything.
  - Each case must leave no double-admitted session, no orphan container and no lost or duplicated
    usage record.
- **Out of scope:** multiple regions, live migration, and resuming a session onto another replica.
  Sessions on a dead replica end explicitly.
- **Budget:** CPU only, with no provider spend.
- **Stop rule:** if fencing needs a design change beyond ADR-002 and ADR-005, write an ADR and check
  with the user first.
- **Result (2026-11-08):** PASS. It stayed within ADR-002 and ADR-005 (see ADR-057). All 8
  process-level crash scenarios passed 3 times. See the
  [evidence](../verification/s2-durable-control-plane.md).

### S3 — Customer surface: deploy and connect without us `ACTIVE: built, proof pending`

- **Build:**
  - `sema app deploy|status|logs|delete` against the control plane;
  - per-tenant API keys for session endpoints;
  - image pulls from a private registry;
  - a usage query per app and tenant;
  - one quickstart document.
- **Prove:** someone who did not build the platform deploys the echo app and a GPU model from the
  quickstart with no help. We record every point where they get stuck.
- **Out of scope:**
  - billing integration and payments;
  - a web dashboard;
  - SSO;
  - certifications.
- **Budget:** CPU for the build, plus one approved GPU run for the GPU-model check.
- **Status (2026-11-08):** built under ADR-058 and passing local process tests. The second-stack
  GPU/duplex check passes on Moshi ([attempt 2](../verification/s3-moshi-result-20261108b.md)).
  Independent outsider onboarding of echo and a GPU model remains; S3 is still ACTIVE.
  Both S3 GPU attempts are consumed. The [CPU tester pack](../verification/s3-outsider-onboarding.md)
  is ready; completion of its CPU part cannot waive the independent GPU requirement or authorize
  a third GPU run. See the
  [surface evidence](../verification/s3-customer-surface.md).

### S4 — Real GPU fleet: warm pools and scaling

- **Build:** use the existing B4 pool on real GPU capacity at one provider and one region:
  - `min_warm` replicas;
  - scale-up driven by the session queue;
  - scale-down when idle.
- **Prove** with a load script of N concurrent sessions across at least two GPU replicas,
  measuring:
  - cold-start time;
  - time to first audio;
  - session success rate;
  - idle cost per hour of `min_warm`;
  - cost per successful session-minute.
  - These become the first numbers for a pricing conversation.
- **Out of scope:**
  - multiple clouds;
  - more than one GPU type;
  - packing above the declared `sessions_per_replica`.
- **Budget:** one approved envelope, sized when S3 is done.

### S5 — Pilot readiness, then one design partner

- **Build only what a named pilot needs:**
  - tenant isolation basics;
  - rate limits;
  - usage export for billing;
  - a status and SLO view (session success, time to first audio).
- **Prove:** one external team runs its own realtime model on the platform for a week, with an
  agreed SLO and usage-based invoicing.
- **Out of scope:** anything the pilot does not ask for.

## After S5 (not scheduled)

Pilot evidence decides between two directions:
- the opt-in tier (packing for Gate B, resume for Gate C), where economics are the moat;
- broader base-tier coverage: WebRTC and HTTP-stream transports, more regions.

MiniCPM-o engine work stays parked unless a pilot needs it.
