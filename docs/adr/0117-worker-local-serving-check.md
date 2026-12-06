# ADR-117 — The worker ingress checks the serving replica locally, not on the control plane

Accepted, 2026-11-27 (user decision; plan 24 A2). Rule 6 and the failure section were added at the user's request before acceptance. Built locally the same day behind the flag ([evidence](../verification/plan24-a2-local-serving-set-20261127.md)); default still `directory`. Related: ADR-093 (ingress refusals
and suspect replicas), ADR-002 (two-layer epochs), [plan 24](../plan/24-session-path-and-recycle.md),
[plan 24a](../plan/24a-oss-study-livekit-pipecat.md) §2.1.

## Context

Every gateway-to-worker request is checked by the worker ingress before it reaches the app
(`pkg/ingress/worker.go` `ServeHTTP`). The request names a replica and generation in its binding
headers, and the ingress asks `serving(replica, generation)`. On a prepared worker that callback
(`cmd/sema-app/prepared_worker.go:168`) is `PreparedWorkerClient.Serving`. It sends a `Replicas`
RPC to the control plane in Stockholm and accepts only if that replica of this agent and epoch is
`ready` at exactly that generation. So every session pays a Finland→Stockholm round trip, plus a
TLS handshake whenever that client connection is cold. Plan 24 estimates 12–20 ms of the 62 ms
TTFT overhead, and it is the suspected source of Phase 1's 30 ms step. The A1 instrumentation
(`X-Semaphore-Ingress-Check-Us`, `ingress_check` stage) measures it on the next run.

The check protects one property: **a gateway request reaches only the replica process the
directory admitted it to.** That process is this replica, at this generation, while it is
serving. Here is who holds each fact today:

| Fact | Who changes it | Who learns first |
| --- | --- | --- |
| Generation (bumped only on `recycling → ready`, `replicas.go:47`) | The agent, after its own restart | The agent |
| `ready → failed` / `starting → ready` / `removed` | The agent | The agent |
| `ready → draining` after the last session ends | The directory (release) | The directory; the agent at its next reconcile |
| Drain, suspend or retire by an operator or rollout | The directory | The directory; the agent at its next reconcile |
| Agent lease lost (fenced) | The directory sweep; the agent self-fences after TTL | Both, within TTL |

Other layers already enforce most of these, independently of the ingress check:

- **Admission** picks only `ready` replicas of a live agent (`pickReplica`), and grant
  admission re-checks agent liveness (`sqlGrantMembersLive`).
- **`BeginUpstream`** runs before every dial. It fences the session row: admitted or connected,
  this gateway and epoch, not ended. A session that ended, or a gateway that lost its lease,
  cannot dial.
- **The mTLS identity** is per allocation epoch. A rejoined agent has a new identity, and the
  gateway dials only the identity named in the lease.

The facts the per-request RPC adds beyond these are the generation, which the agent knows
first-hand, and directory-initiated state changes in the gap between admission and dial.

## Options

1. **Keep the per-request RPC.** Correct today, but costs a control-plane round trip on every
   session, and makes the session path depend on control-plane availability.
2. **Gateway-signed upstream ticket** (plan 24a's outline). After admission, the gateway signs a
   short-lived ticket binding session, replica, generation, identity and expiry. The worker
   verifies it locally, with replay tracking. **Rejected for now.** The gateway process *is* the
   admitting authority (`appdir.Gateway`) and is already authenticated by mTLS; the binding
   headers carry exactly the ticket's claims. A gateway-signed ticket proves nothing the
   gateway's mTLS identity does not already prove. A stolen gateway key would sign tickets too.
   It would add key distribution, rotation, clock skew and a replay cache for no new authority.
   It becomes worth it only if admission moves out of the gateway (A5, or a separate admission
   service), so that the ticket's signer differs from the dialer.
3. **Worker-local serving set (chosen).** The agent already runs its replicas and reconciles
   with the directory every tick. It keeps the set of `(replica, generation)` pairs it is
   serving, and the ingress checks against that set in memory.

## Decision

Option 3: the worker ingress answers `serving(replica, generation)` from a local serving set the
agent maintains. No control-plane call happens on the session path.

The set's rules all **fail closed**:

1. **Empty at start.** An entry is added only after the directory has acknowledged the
   transition to `ready` (`starting → ready`, or `recycling → ready`, at generation+1).
2. **Removed before leaving `ready`.** The agent removes the entry *before* it starts any
   transition away from `ready`: recycle, failure, retirement, removal. So a recycled process is
   never reachable at its old generation, with zero lag. This is stricter than today's RPC,
   which reads the directory rather than the process.
3. **Reconciled every tick with no new RPC.** The `Replicas` rows the reconcile loop already
   reads replace the set as `{(id, generation) : state = ready}` for this agent epoch. Directory-
   initiated drains, suspends and retirements are therefore seen within one tick
   (`AgentConfig.Tick`, default TTL/4 = 2.5 s on a 10 s lease). A slot with a local transition in
   flight is never re-added by a reconcile that read the directory before that transition. A
   per-slot version counter makes the later local change win.
4. **Cleared on fence or shutdown.** When the agent self-fences (`keepLease`: `ErrFenced`, or no
   successful renewal within TTL) or stops, the set is emptied. A worker cut off from the
   control plane therefore stops admitting traffic within TTL, as it stops serving today.
5. **Refusals are unchanged.** A miss is still `X-Semaphore-Ingress-Refusal: not_serving`, so
   ADR-093 suspect marking and reroute behave as before.
6. **Staleness watchdog.** The set records when the reconcile loop last replaced it. If that is
   older than 3 ticks (7.5 s on a 10 s lease), the set is treated as unknown. Every lookup then
   refuses with `not_serving` until a reconcile succeeds again. This covers a process that stays
   alive, with lease renewal still working, while the loop that refreshes the set is stuck. It
   fails closed; it never serves from a stale set. Falling back to today's directory RPC instead
   was considered and rejected: it would hide a stuck agent loop, which needs fixing, not
   masking.

During rollout the prepared worker takes `--serving-check=local|directory` (default
`directory` until the bench has compared both on one stack, then `local`).
`directory` keeps today's RPC exactly. The `ingress_check` setup stage reports which check
answered.

## What happens when something fails

The set is a cache of facts the worker establishes itself, never the source of truth. Losing it
can only mean "serve nothing until rebuilt", never "serve the wrong replica".

| Failure | What happens | Compared with today |
| --- | --- | --- |
| Worker process crashes and restarts | The ingress dies with the process, so nothing is served. On restart the agent reaps every container an earlier incarnation left (`AgentConfig.Reap`, before anything else), then joins as a **new epoch**. `Join` settles everything the old epoch held (replicas `lost`, sessions ended, slots freed). The ingress installs the new epoch's certificate, so a lease naming the old identity cannot complete mTLS. The set starts empty (rule 1). | Same outcome; the empty set matches reality exactly |
| App process inside the container dies | Until the agent sees it, dials get connection refused. The ingress answers `app_unavailable`, and the gateway marks the replica suspect and reroutes (ADR-093). The agent then moves it to `failed`, and rule 2 removes it first. | Identical: today's RPC also says `ready` until the agent reports |
| Whole VM lost | Dials fail and the replica is marked suspect and rerouted. The lease sweep marks its replicas `lost`. | Identical |
| Control plane unreachable | The worker keeps serving admitted sessions until its lease lapses (≤ TTL), then self-fences and clears the set (rule 4). Admission needs the database, so no new sessions start anyway. | Today every dial fails at once; never less safe |
| Reconcile loop stuck, process alive | Restarts cannot go wrong (generations change only through the agent's own restarts, which a stuck loop does not do). Directory-initiated drains would go unseen, so the watchdog (rule 6) refuses everything after 7.5 s. | New risk, closed by rule 6 |
| Set persisted to disk (rejected) | A restarted process would trust entries for processes the reaper just killed. | Not done: the set is always rebuilt, never restored |

## Consequences

- The ingress check drops from a cross-region RPC (plan 24 estimate: 12–20 ms) to a map lookup.
  The session path no longer depends on control-plane availability once admission is done.
- **Bounded staleness, written down.** Between a directory-initiated change (drain, suspend,
  retire) and the agent's next reconcile (≤ one tick), the ingress can still accept a dial for a
  session admitted **before** that change. A session admitted afterwards cannot exist, because
  admission and `BeginUpstream` refuse it. Today such a pre-change session is refused at dial
  time and rerouted. Under this ADR it connects to the replica it was admitted to, which is
  still running and still the same generation, and the drain then waits for it as for any
  connected session. Nothing reaches a recycled, replaced or other-tenant process.
- Generation correctness improves: the set follows the process, not a directory read that can
  lag a local restart.
- A worker that loses the control plane stops serving within TTL (self-fence), not on the next
  request. The bound is the same lease TTL that already governs every replica it owns.
- New code paths in the agent loop: set updates at each transition, a per-slot version counter,
  and a clear on fence. They need tests for each rule above, including the reconcile-versus-local
  race, before the default flips.
- If admission later moves out of the gateway (plan 24 A5), revisit option 2. A ticket signed by
  the admitter, not the dialer, would then add real authority.

## Verification before the default flips

1. Offline: unit tests for rules 1–6, a race test that interleaves reconcile with recycle, a
   stuck-reconcile test for the watchdog, a crash-and-restart test (new epoch, empty set, old
   identity refused), and the existing ingress refusal tests running against both modes.
2. Bench (paid, fresh approval): one stack, the same campaign run once with each mode. Report
   the `ingress_check` stage, TTFT p50/p99 overhead, and whether Phase 1's ~30 ms step
   disappears.

**Default flipped, 2026-12-06 (Plan 31 M0, user decision).** The bench comparison passed in
Phase 2b, and rule 5 gained its refusal test (`TestServingSetRefusalsMatchTheDirectoryCheck`:
empty, old generation, unknown, withdrawn, stale and cleared replicas each get 409 with the
`not_serving` refusal and never reach the app). `--serving-check` now defaults to `local`;
`directory` remains an explicit fallback. The first hosted run on the new default is the M0
campaign.
