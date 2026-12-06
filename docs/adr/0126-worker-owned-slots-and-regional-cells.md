# ADR-126 — Worker-owned slots, quota leases and regional cells

Status — direction accepted by the user, 2026-12-05 ET ([Plan 31](../plan/31-scale-and-robustness.md)
M5). Not built. Each step below is accepted for implementation only after Plan 25 L2 has run and
the previous step's gate has passed. Builds on ADR-002 (epochs), ADR-061 (demand scaling),
ADR-090 (capacity-aware admission), ADR-100 (one control plane, regional edges) and ADR-117
(worker-local serving set).

## Context

Admission today is central. Each session is a PostgreSQL transaction that locks a replica row
(`FOR UPDATE OF r SKIP LOCKED`, `pkg/directory/appdir/sessions.go`), and each waiting session is
a waiter row. The controller holds a fenced lease per placement and fails over (`fleet_run.go`).

Consequences seen or expected:
- **PostgreSQL is the single point of failure for new sessions.** CPU pilot failover: 4 of 40
  connect errors. Before ADR-116 the API never recovered from a 40 s failover.
- **A controller restart stalls admission** that needs new capacity (pilot: wait p50 30.7 s).
- **Cross-region cost.** ADR-100 puts PostgreSQL in one home region and gateways next to the
  GPUs. Admission takes several database round trips; across regions each costs ~100 ms.
- **Spikes are untested.** Throughput is not the limit: 100k concurrent five-minute sessions
  is ~333 admissions/s. The risks are coupling and write amplification while sessions wait.

Full decentralized schedulers (Sparrow, Omega) solve high request rates, which sessions do not
have. What we need is admission that does not depend on one database being up, and state that
stays inside a region.

## Decision

Three steps, in order.

### 1. The worker owns its slots

- The agent already knows its replicas, generations and held sessions firsthand (ADR-117). It
  becomes the **authority for its own free slots**: `claim(session, replica, generation)`
  succeeds only if a slot is free at that generation and the agent's epoch is live.
- Gateways keep a cache of free slots that agents push on every change and on a heartbeat. A
  gateway picks a candidate, claims on the worker over the mutual-TLS connection it already
  dials, and on refusal tries one other candidate (power of two choices) before falling back to
  the central path.
- The claim and the session's later end are written to the agent's outbox and reach PostgreSQL
  asynchronously, exactly once, for billing, quotas and the console.
- Fencing is unchanged: a stale epoch or generation cannot claim; overbooking is impossible
  because only the worker grants its own slots.
- Grants (single use, Plan 25 P2) are redeemed at the worker claim, with the grant's redemption
  recorded in the same outbox entry.

### 2. Quota leases

Hard org limits cannot be checked centrally per session once admission is local. The control
plane leases each gateway (later, each cell) a share of each org's session, GPU and cost limits,
renewed or revoked on a timer. A gateway refuses past its lease. Overshoot is bounded by the sum
of outstanding leases, which the control plane sizes.

### 3. Regional cells

Each region runs its own controller, placement state and admission. The global plane keeps
orgs, members, apps, revisions, secrets metadata and billing. Cells sync revision and quota
state down and usage up. A cell's failure is contained to its region.

## Alternatives considered

- **Keep central admission and harden it (Plan 25).** Required anyway and lands first; it fixes
  latency and overload inside one region but keeps the single point of failure.
- **Gateway-held slot leases** (the control plane hands each gateway a block of slots). Simpler
  claims, but slots strand across gateways and need rebalancing; the worker is the party that
  actually knows capacity, so it should own it.
- **Distributed consensus store per region** (etcd-style). Adds an operational system without
  removing the need for a worker-side check.

## Gates

| Step | Gate |
|---|---|
| 1 | PostgreSQL stopped during load: warm admission continues; afterwards usage reconciles exactly once; P1 (no over-admission) and P2 (single-use grants) hold. |
| 2 | Quota overshoot never exceeds the leased amount under a multi-gateway burst. |
| 3 | Losing one region, or the home region, does not stop admission in other regions. |

## Consequences

- The central path remains as the fallback and as the authority for allocation and billing.
- New failure modes: a stale slot cache (bounded by claim refusals), an outbox backlog during a
  database outage (bounded storage on the worker, with refusal when full), lease expiry while
  the control plane is down (cells keep admitting until leases lapse, then refuse).
- Plan 25 L2 decides when step 1 starts.
