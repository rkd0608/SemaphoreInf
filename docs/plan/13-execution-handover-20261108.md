# Execution scope for the next owner — 2026-11-08

Companion to [plan 12](12-scoped-roadmap.md), not a replacement for its gates. Prepared at the
user's request to scope the remaining tasks and transfer to Claude Code. One active milestone:
**S3**. S4/S5 cards below are conditional work, not approval to skip S3 or allocate compute.

## Product and evidence baseline

Deliver a container-to-session-endpoint product for realtime models, with safe capacity,
long-lived session ownership, warm capacity, lifecycle and usage. No model-specific platform
code; runtime hooks are optional. Implemented transport today: WebSocket. Future protocol
aspirations are not shipped guarantees. Modal is currently a validation compute provider, not
an already-built production fleet backend.

Built: app specs, black-box supervision, admitted/pinned gateway sessions, local pools, restart
and GPU-baseline release, durable Postgres authority/crash reconciliation, tenant keys,
deploy/status/logs/delete/usage CLI/API, encrypted registry auth, contained agents and onboarding
docs. Local CPU evidence is distinct from real hardware results.

Hardware evidence: Qwen3-Omni passed on 2 H100s; corrected Moshi attempt 2 passed on one H100
with two native duplex sessions, fresh generations, restart/baseline guards, exactly two usage
rows and cleanup. See [Qwen](../verification/app-launcher-preflight.md),
[Moshi](../verification/s3-moshi-result-20261108b.md) and original linked JSON reports.
Moshi attempt 1 failed on the validation codec API; its report remains retained. Both S3 GPU
attempts are consumed. Neither success proves continuous-hour stability, fleet scaling,
crash-surviving model state, a pilot or a cost advantage over Modal.

Current reservations: **$212.809999**, not verified billing; image-build billing remains unverified.
No resources/jobs remain registered at handover preparation. No credential values transfer.

## S3 — independent onboarding `ACTIVE`

### S3.1 — Capture the user's CPU quickstart result

- **Owner:** user as independent tester; Claude provides operator provisioning and records evidence.
- **Start:** user volunteered and started a local test; [partial observations](../verification/s3-outsider-observations-20261108.json)
  show one ended echo session and one usage record, but no complete human result. The user
  reported exiting; the exact child shell remained alive and required owner-assisted hangup,
  after which normal cleanup and independent absence checks passed. Collect the user's commands,
  sticking point and assistance/eligibility confirmation before rerunning. Do not replay their
  customer steps on their behalf and label that independent.
- **Available:** [tester pack](../verification/s3-outsider-onboarding.md),
  [quickstart](../quickstart.md), `infra/validation/s3_onboarding.py` operator shell and
  `infra/validation/s3_echo_client.py` example client. Operator check and direct CPU client fixture
  pass; these are engineering checks only.
- **Do:** user runs `python3 -m infra.validation.s3_onboarding` from the existing checkout,
  follows the CPU quickstart in the supplied shell, records commands/results and sticking points,
  and exits to clean up. No cloud credentials are needed.
- **Accept:** independent tester identity/eligibility and quickstart hash recorded; deploy,
  ready/status/logs, two distinct session IDs, two metered sessions and delete observed; cleanup
  reconciled. Assistance must be retained explicitly, not relabelled unaided.
- **Evidence:** a dated sanitized human-result file linked from the tester pack and task board.
  Never include keys, full environment dumps or credential-bearing headers.
- **Budget:** local CPU only. Register live processes/containers before starting them.
- **Stop:** unavailable tester or missing observations means pending proof, not permission to
  manufacture a pass. Do not expand operator packaging into a general installer or dashboard.

### S3.2 — Fix only observed onboarding blockers

- **Depends:** actual S3.1 sticking point, not a hypothetical missing feature.
- **Do:** smallest CLI/docs/operator correction tied to that point; verify the changed behavior
  with a focused engineering check. Record assistance and a separate follow-up tester attempt.
- **Accept:** original failure retained, correction explained, and subsequent user observation
  recorded. An agent regression alone does not close independent acceptance.
- **Budget:** CPU only; no model/engine patch, unrelated cleanup, new protocol or GPU allocation.
- **Stop:** platform contract/design change needs a specific ADR/user decision before expanding.

### S3.3 — Resolve independent GPU onboarding and close S3

- **Known scope conflict:** plan 12 literally requires an independent person to deploy **echo and
  a GPU model** unaided. The agent-run Moshi technical proof does not satisfy the human GPU part.
  The two-attempt cap is already consumed.
- **Do next:** after the CPU result, present the exact remaining gap and ask the user to choose
  an explicit scope decision: retain that human GPU proof with a specifically approved exception
  and new bounded campaign, or explicitly amend acceptance to independent CPU onboarding plus
  the existing technical GPU evidence. Neither choice has been made or implied by this handover.
- **Accept:** the original independent requirement is actually met, or a dated user-approved
  acceptance amendment is recorded honestly; all remaining S3 checks/evidence reconcile.
- **Budget:** no third S3 GPU attempt without explicit exception, fresh single-use authorization,
  reviewed immutable plan, allowance entry and fresh process-only credentials.
- **Stop:** do not silently waive the human GPU requirement or rename a third run as S4.

## S4 — real GPU fleet `ACTIVE by user decision 2026-11-08`

**User decision (2026-11-08):** "no start with s4" was the user's reply when asked about running
S3.1 attempt 2, which they answered "Later". S4 starts before S3 is accepted, by the user's
explicit choice.
- **S3 is not waived.** S3.1 attempt 2 and the S3.3 GPU-onboarding decision remain open, and are
  recorded as pending.
- **S4 work order:** CPU work first, starting with S4.1. Any GPU campaign (S4.5) still needs
  fresh, separate approval.

These cards make plan 12's fleet requirement executable. CPU work precedes any proposed GPU
campaign. At its start freeze provider, region, GPU class, workload, timeouts, load, pass bounds
and a complete CPU/GPU/build/storage/network cost estimate. No monetary envelope is approved now.

### S4.1 — One-provider replica allocator and ownership `DONE 2026-11-08`

Evidence: [S4.1 allocator and reconciliation](../verification/s4-1-allocator-reconciliation.md) and
[ADR-059](../adr/0059-replica-allocator-ownership.md). Fake provider only; the concrete Modal
adapter moves to S4.2/S4.5.


- **Build:** one provider interface for create, inspect, list/reconcile and terminate; desired vs
  observed replica lifecycle; exact deployment/spec/allocation identity; bounded create/delete.
  Reuse the existing app lifecycle and launcher lessons rather than embedding model logic.
- **Prove on CPU/fakes:** create success/failure/ambiguous result, controller restart, late/duplicate
  result and failed termination. Unknown allocation keeps ownership/cost visible; never blindly
  repeat create. Every created resource has one owner and a cleanup path.
- **Done:** executable CPU contract tests and a reconciliation evidence file, not only a design.
- **Stop/out of scope:** one provider, one region, one GPU class. No provider marketplace,
  Kubernetes rewrite, multi-cloud abstraction exercise or new model integration.

### S4.2 — Reachable shared control plane and independently placed replicas `DONE 2026-11-08`

Evidence: [S4.2 shared control plane](../verification/s4-2-shared-control-plane.md) and
[ADR-060](../adr/0060-shared-control-plane-agent-api.md). This is a single-Docker-host topology;
provider reachability and the Modal adapter move to S4.5.


- **Build:** run the authoritative DB/API/gateway outside ephemeral GPU replicas; agents can
  reach the same authority and gateways can reach their advertised endpoints. Define authenticated
  network paths and operator provisioning. No raw secrets baked into images or customer env.
- **Prove on CPU:** at least two independently addressed agents plus the shared directory and
  gateway(s); correct routing/pinning, member fencing, agent/gateway restart, authority outage,
  cleanup and exactly-once accounting. Extend the existing S2 evidence for the actual network
  topology. A DB/API copied separately into each GPU container is not fleet authority.
- **Done:** declared topology, runnable setup and retained cross-agent failure/routing evidence.
- **Stop/out of scope:** no seamless session migration or model-state recovery; affected sessions
  end explicitly. Do not claim cross-host operation from same-process mocks.

### S4.3 — Session-demand scaling, warm capacity and safe drain `DONE 2026-11-08`

Evidence: [S4.3 demand scaling](../verification/s4-3-demand-scaling.md) and
[ADR-061](../adr/0061-session-demand-scaling.md). Docker provider on one host; the Modal adapter and
real cold starts are S4.4/S4.5.


- **Build:** reconcile minimum warm replicas, queued session demand, configured maximum replicas
  and idle scale-down through S4.1. Keep in-flight sessions pinned; drain before ordinary removal.
  Account for model loading time, failed replicas and exhausted budget/capacity.
- **Prove on CPU:** warm floor; queued demand adds capacity; maximum remains enforced; queued
  admission has a bounded declared timeout; live sessions survive ordinary scale-down; surplus
  idle replicas disappear; cancellation/failure/shutdown leaves no forgotten allocation.
- **Done:** state-transition and end-to-end CPU evidence tied to the shared directory/allocator.
- **Stop/out of scope:** never exceed declared sessions per replica, terminate active sessions to
  make scaling look fast, assume model concurrency or weaken bounds after a failing run.

### S4.4 — Load, reliability and cost measurement harness `DONE 2026-11-08`

Evidence: [S4.4 harness](../verification/s4-4-load-harness.md) and [ADR-062](../adr/0062-load-reliability-cost-harness.md).
The [S4.5 proposal](../verification/s4-5-campaign-proposal.md) is frozen and **not approved**; four CPU blockers remain
before asking for approval.


- **Build:** a repeatable workload with per-session identity, start/end/outcome, queue wait,
  model cold-start, protocol-aware first-audio time, continued media activity and usage matching.
  Audio interpretation belongs in the workload probe, not base gateway/model-specific code.
  Record warm-idle cost and cost per successful session-minute including failed/idle capacity.
- **Prove on CPU:** overlapping sessions, queue saturation/refusal, disconnects, failure attribution,
  missing/duplicate usage and harness cleanup. Preserve failures in the denominator/accounting.
- **Done:** executable harness plus a proposed GPU campaign with immutable inputs, criteria and
  full resource ownership/cleanup plan. Separate estimates/reservations from actual billing.
- **Stability scope to freeze:** include a sustained healthy-session check before claiming
  long-duration stability. A proposed one-hour base-tier soak is not approval to resume paused
  MiniCPM-o Gate A; choose workload/cadence/limits and budget explicitly. Do not promise indefinite
  sessions or crash recovery from a sustained healthy-connection result.

### S4.5 — Approved real-fleet proof and checkpoint `STOPPED FOR SCOPE REVIEW 2026-11-08`

- **Modal CPU rehearsal:** PASS ([report](../verification/s45-rehearsal-20261108.json)).
- **GPU attempt 1:** FAIL. Not ready in 1800 s: Kyutai's image downloads dependencies at start
  ([result](../verification/s45-fleet-result-20261108.md)).
- **Attempt 2 (cache volume and CPU prewarm):** FAIL in the prewarm before any GPU; cause
  uncaptured ([result](../verification/s45-fleet-result-20261108b.md)).
- Both allowed attempts are consumed. The user must decide the next scope.


- **Depends:** S4.1–4.4 CPU evidence and fresh user approval of the frozen campaign.
- **Run/prove:** at least two real GPU replicas with overlapping sessions, measured scale-up,
  warm capacity, safe scale-down and final cleanup. Measure cold start, first audio, success rate,
  idle cost and cost per successful session-minute. Record sustained-session results only for
  the duration/workload actually run; do not use frame counts as an uptime claim.
- **Done:** actual provider/GPU report with run/spec/resource IDs, timing/cost provenance, usage,
  cleanup and explicit limits. Do not claim distributed production reliability from one campaign.
- **Budget/stop:** each run separately approved and single-claim; no more than two S4 GPU attempts.
  Report failure before one bounded correction; after a second failure stop for user scope review.
  No fallback hardware, hidden allocations, model patches or automatic retries.

## S5 — named pilot, then one week of evidence `CONDITIONAL`

### S5.1 — Freeze one pilot's requirements

- **Depends:** S4 proof and a named external team supplied/authorized by the user.
- **Define:** their model/container, session lifecycle, traffic envelope, expected duration,
  quality/SLO, failure behavior, budget, data handling and success/cost measurement. Distinguish
  first-byte from first-audio and reconnection from recovery of model memory.
- **Done:** a brief the pilot accepts, with a fixed required feature list and stop/rollback rules.
- **Stop:** no invented design partner or unsolicited outreach/messages. No generic enterprise
  feature program before a pilot actually needs it.

### S5.2 — Implement only pilot-required production controls

- **Build as required:** tenant isolation/auth checks, session-admission limits/quotas, usage
  export for invoicing, status/SLO visibility and operator failure/cleanup runbooks. Determine
  transport/TLS/secret handling from the real deployment boundary.
- **Prove:** cross-tenant access refusal, bounded capacity/limits, correct export/accounting and
  relevant operational failures on CPU before separately approved production-like runs.
- **Done:** pilot acceptance checks and an observable, reversible deployment plan.
- **Stop/out of scope:** no dashboard, payments integration, SSO, certifications, new regions or
  other transport unless explicitly required and separately scoped for that pilot.

### S5.3 — Run and evaluate the pilot

- **Do:** the external team runs its own realtime model for one week under the agreed SLO and
  budget; retain success/failure/latency/session-duration/cost evidence and usage-based invoicing
  evidence. Establish actual customer baseline and feedback.
- **Done:** observed week, operator incidents, customer outcome and explicit continue/change/stop
  decision. One pilot is not the vision's separate two-pilot Gate E.
- **Budget/stop:** user-approved resource envelope and live job ownership required; no open-ended
  service authorization is implied by this roadmap. Stop per agreed safety/cost/SLO bounds.

## After the pilot — decide from evidence, not automatic backlog expansion

| Possible work | Trigger and proof needed | Current status |
|---|---|---|
| Better session density | Customer cost bottleneck; compare dedicated and naive packing at identical quality/SLO, including idle/failure costs. Adopted Gate B targets >=25% useful-session economics improvement. | Parked; no advantage proved |
| Reconnect/continuity hooks | Named workload values retained state; declare resident reconnect vs process-crash recovery vs migration separately, with honest unsupported state loss. | Parked; never required for base hosting |
| HTTP streaming / WebRTC | Actual customer transport need; separate routing/lifecycle/conformance scope. | Not implemented base-tier guarantees |
| More regions/providers/BYOC | Demand and measured operational/economic reason after one fleet works. | Unscheduled |
| Model/hardware profiles and benchmark corpus | Permissioned real workloads and measured reuse; compare against strong existing providers. | Thesis, not an existing moat |

[Modal's documented sticky sessions/session autoscaling](https://modal.com/docs/guide/sticky-sessions)
and [warm pools/scaling controls](https://modal.com/docs/guide/scale), checked 2026-11-08, overlap
basic platform features. Do not sell container affinity or warm pools alone as unique. Our proposed
advantage is measured realtime reliability/session economics and reduced customer operational work;
no comparative performance/cost advantage has been established.

## Working rules for Claude

Read the fresh `.agent-harness/handovers/<id>/CLAUDE.md` and claim writer ownership first using a
unique stable session ID. Use this exact existing dirty checkout; no worktree, broad reset,
staging/commit/push or raw transcript/credential copy. Preserve external source trees and prior
reports. Read current evidence over old status summaries. Tests should cover changed behavior;
do not rerun engine/handover suites for docs changes. Register live jobs before starting them,
resolve cleanup before handoff, and refresh curated evidence hashes when referenced files change.

GPU credentials do not transfer. Ask the user for fresh process-only test credentials only when a
separately approved hardware run is due. Never reuse consumed authorization. MiniCPM-o Gate A,
engine patches, exact restore and optimization remain parked. The present human result/scope gap
is a reason to wait for the user's observations/decision, not to work ahead on S4 secretly.
