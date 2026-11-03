# 06 — Fault Tolerance, Partial-Failure Design, Operations

## 1. Design principles (fault-tolerance doctrine — ADR-012)
1. **No single authority without durability; no durable state without a restore plan.** Only the Postgres ledger is authoritative (sync standby + witness). Every durable artifact has a verified re-derive path. Nothing exists whose loss is silent.
2. **Fencing everywhere (adversarial-ish).** `lease_epoch` checked by three independent enforcers — directory CAS, gateway filter, runner self-fence — plus metering validation. Ghost-writer class fails at all layers.
3. **Idempotent by construction.** Epoch bump, metering fold, session events: retries are assumed everywhere; correctness never depends on their rarity.
4. **Bounded blast radius.** Gateway=0 (stateless) · Shape-B runner=1 session · Shape-A engine=per-engine cap (checkpoint-recoverable) · AZ=pool eviction with placement; never a global pause.
5. **Fail fast with reasons, never silently.** Overload → retryable rejection; unrecoverable state → `session.state_lost{reason}`; latency never silently deteriorates (reject-before-degrade).
6. **Bounded degradation.** Explicit drop orders, IO caps, backpressure hysteresis; queues that cannot grow get policies, not OOMs.
7. **Gray-failure posture.** "Up" ≠ "good": agent watchdogs CPU iowait, ECC counters, snapshot-IO saturation, `heartbeat_lost_s` → suspicion tokens → cordon before sessions are lost.

## 2. Failure-mode table (each row maps to chaos test in 05 §3)

| # | Failure | Blast radius | Detection | Response / guarantee |
|---|---|---|---|---|
| F1 | WS drop mid-session | 1 client | conn close | resume path; no state loss where supported; honest `state_lost` |
| F2 | WebRTC ICE restart | 1 client | trickle fail | re-establish ICE; model state untouched |
| F3 | Gateway process crash | 0 sessions | CP heartbeat | reconnect + rebind; client replay from last ack |
| F4 | Gateway host loss | its sessions | inventory sweep | hash-ring rebalance; bounded new-create backpressure |
| F5 | Reconnect thundering herd | per-tenant | rate detector | per-session jitter + token bucket |
| F6 | CP crash | 0 sessions | systemd/liveness | restart-and-reconcile sweep; ledger = authority |
| F7 | Postgres failover mid-write | momentary 409s | driver/ld | sync standby + witness; clients/agents retry on 409 |
| F8 | Runner crash mid-chunk | 1 session | agent watchdog | checkpoint-or-honest-lost; never silent restart |
| F9 | Zombie runner (GC pause > lease TTL) | 1 session | lease expiry sweep | self-fence on revive; checkpoint + park |
| F10 | Engine OOM / VRAM thrash | ≤ engine cap | DCGM + engine errors | shed newest; reject w/ capacity code before active SLO miss |
| F11 | GPU ECC/Xid burst | 1 host | DCGM | cordon; migrate iff `C_move < C_stay`; else drain at close |
| F12 | NVMe full | 1 host | disk watchdog | snapshot writes fail-closed; host stops taking new sessions |
| F13 | Object store unreachable | restores affected | store timeouts | prior manifest preserved; declared recompute path |
| F14 | Corrupted snapshot | regenerate-at-restore | CRC + schema check | previous manifest; else recompute; alert |
| F15 | Restore slower than cold start | 1 session | measured vs declared | pick min cost; explicit `degraded_from_replay` |
| F16 | State growth past max | 1 session | budget check | policy ladder; unsupported ⇒ shed before SLO miss, reason-coded |
| F17 | Slow/paused client | 1 session | lead/underrun | pause if `pause_capable`, else counted waste |
| F18 | Postgres split-brain threat | writes fail-closed | quorum-loss alarm | ledger safe > available; 409s; no double-owner |
| F19 | Two gateways claim a session | possible misroute | epoch filter | stale gateway traffic inert-dropped + counted |
| F20 | Duplicate metering ticks | none | idempotent fold | exact-once totals; reconstructed == billing view |
| F21 | Price change mid-session | none | list-version stamp | grandfathered; new sessions only |
| F22 | Quota exhaustion | 1 tenant | pre-flight | reject with quota code; fairness intact |
| F23 | Greedy tenant app | their sessions | buffer/ingress caps | strict caps; drop-lower-priority; audit trail |
| F24 | Gray failure (wedged engine) | host sessions | watchdog limits | cordon via suspicion tokens; zero session loss |
| F25 | Provider Slot A outage | dev/CI nodes | broker health | prod (B) unaffected; burst per plan |
| F26 | Bad config rollout | region-tiered | staged + canary | cohort pinning; immediate rollback |
| F27 | Wall-clock skew | none | NTP monitor | session_clock monotonic; fencing unaffected |
| F28 | Shape-A engine crash | ≤ engine cap | agent | per-cap recovery; cap bounds blast radius |
| F29 | Snapshot upload starves IO | co-located | per-session caps | rate-capped; defer; no shared-bandwidth bankruptcy |
| F30 | Runner↔gateway partition | those sessions | liveness + lead SLO | client-facing resume; migrate iff `C_move < C_stay` |

Most rows collapse into two invariants: **(I1) one owner per lease_epoch (3-layer enforced)** and
**(I5/I6) every durable artifact verifiable and re-derivable**. Tests assert invariants under
injection — not bespoke per-failure logic.

## 3. Explicitly NOT solved in MVP (honesty list — trigger criteria in 07 §2)
- Region loss ⇒ sessions there are `LOST{region_lost}`; cross-region migration out.
- Cross-region resume / global placement (Stage ≥ 3).
- Directory quorum beyond single region.
- MicroVM adversarial isolation (containers first; planned upgrade post-Gate B).
- Mid-session provider failover for the prod pool (sessions complete on their pool or drain).

## 4. Metrics & alerting

| Group | Metrics |
|---|---|
| Experience | TTFO, interaction latency, lead, cadence misses, underruns |
| State | resident bytes, spill bytes, restore time distribution |
| Infrastructure | GPU util, memory util, sessions/GPU, IO caps engagement |
| Reliability | resumed %, `state_lost_total`, `stale_epoch_elected` (page-worthy >0), gateway ring skew |
| Economics | cost & revenue per session-min, idle GPU-minutes, waste counters |
| Quality proxies | generated fps, audio RTF, per-model scores |

Top alerts: `stale_epoch_elected > 0` · `state_lost_total` rising · Postgres quorum loss ·
restore p95 breach · admission-rejection spike · ECC-cordoned-host count · engine crash rate/model ·
billing drift >0.05% · epoch-commit p99 breach · quota storm. Each alert links a runbook (§5).

## 5. Runbooks (written in Phase 5, exercised in chaos CI)
R1 runner failover · R2 gateway rotation & rebinding · R3 engine version bump · R4 node cordon/drain ·
R5 Postgres failover · R6 provider slot loss/burst · R7 config rollback · R8 state_lost incident &
postmortem template.

## 6. Security baseline (operative in MVP)
Tenant namespaces · TLS everywhere · short-lived session credentials (session-bound; epoch validated
separately) · KMS-encrypted tenant-scoped snapshots · signed model images · container isolation
(no-priv + seccomp + per-model egress) · audit logs · retention TTLs. SOC 2 controls designed-in;
certification deferred. Adversarial BYOM posture: containers today, microVM upgrade path defined
(post-Gate B, trigger written in 07 §2).
