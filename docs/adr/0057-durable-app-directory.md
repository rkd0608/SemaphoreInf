# ADR-057: Durable, crash-safe app directory for the black-box tier

- **Status:** Accepted 2026-11-08. This is plan 12 task S2, approved by the user: "start with S2
  and work your way down".
- **Extends:** ADR-002 (fenced epochs), ADR-005 (Postgres is the only authority) and ADR-056 (the
  black-box app contract).
- **Replaces:** nothing. The in-memory `appcontrol.Controller` stays as the single-process
  development authority.

## Problem

Today the gateway process holds all black-box session state in memory: admission, capacity,
pinning and recycle state. Usage goes to a local file. If that process crashes, it forgets which
sessions are live. It also cannot coordinate replicas that run on other machines.

## Decision

Postgres holds the session and replica directory. Gateways and agents are separate, restartable
processes that coordinate only through it. No component trusts its own memory after a restart.

1. **Members:**
   - Every gateway and agent process joins as a member with a lease.
   - Joining always increments that member ID's **epoch**, so a restarted process fences its
     previous incarnation.
   - Every write is conditional on the writer's current epoch and an unexpired lease. A stalled
     or partitioned process that comes back cannot change anything; it gets `ErrFenced`.
   - This is ADR-002's fencing applied to processes rather than model sessions.
2. **Replicas:**
   - Each replica is a row owned by one agent epoch: app, spec digest, endpoint, capacity, number
     of held sessions, generation and state.
   - States run `starting → ready → draining → recycling → ready`, or end at `failed` or `lost`.
   - A `CHECK (held <= capacity)` constraint makes over-admission impossible, even with
     buggy callers.
3. **Admission:**
   - One transaction picks a `ready` replica with free capacity. The replica must match the
     gateway's spec digest, and its owning agent must be live at the recorded epoch.
   - The pick uses `FOR UPDATE SKIP LOCKED`, increments `held`, and inserts a session pinned to
     the replica's generation and the gateway's epoch.
   - With no capacity, the gateway retries until its queue timeout, then refuses.
4. **Session liveness follows its gateway.** There are no per-session heartbeats. A session is
   live while its gateway's lease, at the recorded epoch, is live.
5. **Release:**
   - One transaction ends the session, inserts its usage row and decrements `held`.
   - The usage row's primary key is the session ID, so recording twice is impossible.
   - It also marks the replica `draining` when the upstream connection was touched and the app
     restarts after each session.
6. **Sweeping:**
   - Any member may sweep, and sweeping is idempotent.
   - A session whose gateway is expired or re-epoched ends as `gateway_lost`. It is billed up to
     the gateway's last confirmed renewal, and its replica is drained, because the model was
     touched.
   - A session whose replica's agent is gone ends as `replica_lost`, and the replica is marked
     `lost`.
7. **Recovery:**
   - On start, an agent joins with a new epoch, so all its old replica rows are already fenced.
   - It reaps every container carrying its `semaphore.agent=<id>` label before it creates fresh
     replicas. Orphans cannot survive an agent restart.
   - A gateway that cannot renew before its lease runs out closes all of its client connections
     with an explicit reason. This is self-fencing (I4): it never keeps serving traffic the
     directory has already ended.
8. **Time:** the database clock alone is the time authority (`now()`), so node clock skew cannot
   change lease outcomes.

## Implementation

- **Code:** `pkg/directory/appdir`, inside the ADR-001 directory boundary.
- **Schema:** `infra/migrations/0004_app_directory.sql`.
- **Commands:** `sema-app migrate|agent|durable-gateway|usage`.
- **Evidence:** [S2 proof](../verification/s2-durable-control-plane.md).

## Consequences

- A gateway crash ends its clients' sessions, as it must, since they were connected to it. A new
  connection gets a new session.
- An agent crash ends sessions on its replicas, explicitly. Moving a live session to another
  replica is resume (Gate C, opt-in), not part of this decision.
- A Postgres outage shorter than the lease does not affect live sessions, but new admissions are
  refused. A longer outage ends sessions explicitly and reaps replicas. Usage stays exactly once.
- **Replica counts in S2:** each agent runs a fixed number of replicas. Queue-driven scaling across
  nodes (`min_warm`, `max_replicas`) is S4.
- **Spec source in S2:** gateways and agents still read the spec from a file. A stored app registry
  and the deploy API are S3.
