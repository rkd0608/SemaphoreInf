# 05 — Testing, Verification, and Performance

## 1. Core invariants (the system's constitution)

| ID | Invariant | Enforced by |
|---|---|---|
| I1 | **No two accepted writers per `lease_epoch`, ever** | Directory CAS insert + gateway epoch filter + metering validation (defense in depth) |
| I2 | `lease_epoch` strictly increases; on expiry the sweep bumps and reassigns | Directory sweeper; late writers dropped AND counted (`stale_epoch_elected` metric) |
| I3 | No lost *acked* message within a live epoch after failure; no duplicate *accepted* message after recovery | At-least-once + seq + client-side dedupe |
| I4 | Revived runner **self-fences**: refresh lease before emitting anything, else checkpoint-and-park | Runner revive protocol |
| I5 | Checkpoint manifests atomic-last; restore verifies (schema_version, CRC, state_epoch); corrupt ⇒ previous manifest ⇒ declared recompute | Manifest protocol + restore verifier |
| I6 | Resume context = **committed (heard) content only**; unplayed remainder explicitly cancelled | Playback ledger + history-commit |

Every fault-table row in 06 exists to assert I1–I6 hold under injection.

## 2. Test pyramid

| Layer | Scope | Where | Cadence |
|---|---|---|---|
| Unit | Pure logic (admission math, fold, hash ring) | PR CI | every push |
| Property tests | Billing fold idempotence, epoch monotonicity, placement inductiveness | PR CI | every push |
| Deterministic simulation | Scheduler/placement over simulated fleet w/ injected failure scripts | PR CI + nightly | nightly |
| Chaos suite | Full-system fault injection CH-01..CH-30 | nightly GPU CI + pre-Gate | nightly |
| Conformance suite | Adapter correctness (§4) | PR (no-GPU subset) + GPU CI (full) | every engine or adapter bump |
| Perf regression | Budgets §6 via sim + flamegraphs | PR + weekly | weekly |
| Soaks | 60-min/8-hr sessions, leak checks | nightly GPU CI | nightly |

## 3. Chaos catalog (each = inject  § assert)

| ID | Inject / scenario | Assert |
|---|---|---|
| CH-01 | WS drop / ICE restart mid-session | resume path; no state loss where supported; honest `state_lost` otherwise |
| CH-02 | Gateway process crash + host loss | zero session loss; ring rebalance; client replay from last ack |
| CH-03 | Reconnect storm post-outage | per-session + tenant rate caps; no thundering-herd collapse |
| CH-04 | CP process crash | stateless restart; ledger reconcile; no double ownership |
| CH-05 | Postgres primary failover mid-write | 409-on-failover; CAS safe; witness quorum held |
| CH-06 | Runner crash mid-chunk | F8 flow: checkpoint-or-honest-lost; never silent restart |
| CH-07 | Runner GC pause > lease TTL | revive self-fence; zero post-revive emissions from old epoch |
| CH-08 | Engine OOM / VRAM thrash | shed newest gracefully, reject-with-capacity before active SLO miss |
| CH-09 | GPU ECC/Xid burst | cordon; migrate iff C_move < C_stay; sessions finish or drain |
| CH-10 | NVMe full | snapshot writes fail-closed; host stops taking new sessions |
| CH-11 | Object store unreachable during snapshot | prior manifest preserved; recompute path honored |
| CH-12 | Corrupted snapshot bit-rot | CRC/schema detect; previous manifest; alert |
| CH-13 | Restore slower than cold start | scheduler picks min cost; explicit degraded_from_replay |
| CH-14 | State growth beyond declared max | policy ladder; unsupported ⇒ shed before SLO miss |
| CH-15 | Slow client / paused player | pause (if pause_capable) or counted waste; no cascade |
| CH-16 | Postgres network partition | writes fail-closed (safe > available for ledger) |
| CH-17 | Two gateways claim same session post-partition | epoch fencing makes stale gateway traffic inert |
| CH-18 | Duplicate metering ticks | exact-once fold; reconstructed == billing view |
| CH-19 | Price-list change mid-session | grandfathered; only new sessions reprice |
| CH-20 | Tenant quota exhaustion | reject with quota code; shared-pool fairness intact |
| CH-21 | Greedy tenant floods buffers | per-session caps; drop-lower-priority; audit trail |
| CH-22 | Gray failure (up but wedged engine) | watchdog sanctions; zero session loss |
| CH-23 | Provider Slot A outage | prod (Slot B) unaffected; burst wiring validated |
| CH-24 | Config rollout error | staged + canary cohorts limit blast radius |
| CH-25 | Host wall-clock skew | session_clock monotonic unaffected |
| CH-26 | Shape-A engine crash (multi-session) | per-cap recovery for every session on engine |
| CH-27 | Snapshot upload starves active IO | per-session IO caps hold; backpressure, no starvation |
| CH-28 | Runner↔gateway mesh partition | resume path; migrate iff beneficial |
| CH-29 | Second client steals resume token | takeover semantics; `session.taken_over` |
| CH-30 | Crash *during* checkpoint write | manifest-last atomicity: previous manifest valid |

## 4. Adapter conformance suite (the Gate-D machine)
Groups: G1 protocol correctness (vocabulary + capability negotiation) · G2 checkpoint/restore roundtrip
(incl. crash-during-checkpoint: CH-30) · G3 fencing-under-crash (I1/I4 respected by adapter) ·
G4 corrupt-snapshot + schema-mismatch behavior (I5) · G5 pause capability semantics (D8) ·
G6 memory-policy ladder (CH-14) · G7 restore-vs-cold cost declaration accuracy against measured times.
**Rule: a model is "onboarded" only when its adapter passes the full suite on GPU CI. No bespoke paths.**

## 5. Billing invariants (property tests)
- Fold idempotence: replaying ticks never changes totals.
- Reconstructed session ledger == billing view (tolerance 0; corrections only via audit records).
- Dead-epoch ticks: dropped and counted; never merged into totals.
- Price grandfathering: mid-session price-list change never affects a running session's rate.

## 6. Performance budgets (measured, CI-gated)

| Path | p99 budget | Mechanism |
|---|---|---|
| Gateway per-event perimeter (frame in → relayed) | ≤ 1 ms added | pooled buffers; no per-message allocs; non-blocking relay |
| Gateway→runner relay + epoch filter | ≤ 500 µs | O(1) epoch check; batched sampling |
| Adapter added latency (runner→engine, clock bookkeeping) | ≤ 2 ms | per-session owned state, no lock contention |
| CP admission decision | ≤ 20 ms | in-memory snapshot; async I/O |
| Epoch bump ledger commit | ≤ 15 ms | single-row CAS insert; Postgres tuning |
| Metering ingest | ≥ 5k ticks/s | batched COPY; idempotent fold |
| Fleet snapshot update (300 nodes) | ≤ 50 ms/sweep | delta-only heartbeats |
| Restore (≤4 GB host state) | ≤ 2 s p95 | pinned buffers + IO caps |
| Snapshot upload (rate-capped) | ≤ 8% host NVMe throughput | per-session caps |

CI: sim-based regression suite on scheduler/gateway/admission PRs; >10% budget regression = fail with flamegraph attached. GPU CI captures sessions/GPU curve, restore p95, and Gate B raw evidence weekly.

## 7. Benchmark harness & pass thresholds (pre-pilot minimums)

| Metric | Threshold |
|---|---|
| 60-min session completion (controlled env) | >99% |
| Duplicate / stale events | 0 |
| p99 cadence miss (agreed workload) | <1% |
| Reconnect correctness | 100% logical continuity |
| Overload behavior | existing-session SLOs preserved |
| Memory growth | <2% unbounded after stabilization |
| Billing error vs metered runtime | <0.1% |
| Deployment reproducibility | clean deploy from config |

## 8. GPU CI nightly checklist
60-min + 8-hr soaks · leak check · resume-cost distribution · conformance (per adapter) · chaos sample (rotating CH set) · perf spot reports · engine-bump conformance gate (every image-tag bump).

## 9. Definition-of-Done mapping
Each phase (04 §3) is done when its evidence exists **and** the relevant invariants/chaos rows are green in CI — not when code merges. Gate reviews use this doc's thresholds verbatim.
