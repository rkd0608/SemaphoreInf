# S4.3 evidence: session-demand scaling, warm capacity and safe drain (2026-11-08)

- **Task:** plan 13 S4.3 (user: "Yes, start S4.3"). S3 stays open; it is not waived.
- **Design:** [ADR-061](../adr/0061-session-demand-scaling.md).
- **Spend:** CPU only, no cloud or GPU.
- **Result: PASS.**

## What was built

- **Durable demand.** A gateway that cannot admit a session records a waiter, with an expiry,
  until the session is admitted or refused at the declared queue timeout
  (migration [0008](../../infra/migrations/0008_app_waiters.sql)).
- **Scaler** (`pkg/directory/appdir/scaler.go`). It runs under the fenced controller lease
  (ADR-059) and each pass:
  - reconciles the provider;
  - releases dead allocations (no usable replica after the startup timeout) and stale ones
    (app deleted or redeployed, released only once empty);
  - computes `desired = clamp(max(min_warm, ceil((held + waiters) / sessions_per_replica)),
    0, max_replicas)`;
  - scales up, bounded by `max_replicas` and a cluster-wide allocation cap that serves as the
    budget bound. Loading and unknown allocations count as supply.
  - scales down only when no session waits, one replica per pass. It retires a replica that has
    been ready and empty for the idle period, atomically against admission, then releases its
    allocation.
- **Per-allocation agent tokens.** The allocator mints a token bound to the allocation ID and
  revokes it on release.
- **Docker provider** (`pkg/provider/dockerprov`): a real implementation of the S4.1 interface.
  Each allocation is one labelled container running a contained agent. The token travels
  through a `0600` env file, not argv. A failed `docker run` counts as a definite "not created"
  only when no container exists afterwards.
- **Controller command:** `sema-app controller`. It is part of the control plane and holds the
  database credential.

**Fix found by the proof:** a version-bound (allocated) agent may now claim up to
`max_replicas`. Before, the S3 placement cap (`max(min_warm, 1)`) refused replicas the scaler
had deliberately created beyond `min_warm`. Generic agents keep the S3 cap.

## Proof: `TestS43SessionDemandScaling`

The S4.2 control-plane containers (database, API, gateway with a 20 s queue timeout) run with a
**real `sema-app controller` process**. That controller starts and stops contained-agent
containers through Docker on demand. The app is echo with `min_warm 1`, `max_replicas 3` and
one session per replica.

| Scenario | Result |
|---|---|
| Warm floor | Exactly 1 allocation, container and ready replica before any session |
| Queued demand | A second client, with no free slot, waited while the controller allocated a new container. It was **admitted after 0.8 s** (container start included) on a different agent |
| `max_replicas` and the queue bound | With 3 sessions, a 4th client was **refused after the 20 s queue timeout**. Allocations sampled every 200 ms never exceeded 3. No waiter rows were left |
| Safe scale-down | After the other sessions closed, idle surplus was retired down to the allocation holding the still-open session. That session kept echoing, and its allocation was never released |
| Warm floor after drain | 1 ready replica kept when no session remains |
| Controller `kill -9` during scale-up | A queued session was still served after the restarted controller (new epoch) resumed from the ledger. Ledger and provider agree: running allocations equal running containers, with nothing left in `intent` or `unknown` |
| Delete | Every allocation released, every container gone, every agent token revoked |

Invariants were checked as in S2/S3: exactly-once usage, consistent `held` counts, and no open
session on a lost replica.

**Run history, kept as found:**
- **Run 1** did not start: a compile error I missed. I wrongly reported it as running.
- **Run 2** found the claim-cap conflict above. It also exposed a test-setup gap: the store
  tests lacked the new migrations.
- **Run 3** failed one scenario because the open-but-quiet session hit the echo spec's 30 s
  idle limit, which is correct platform behaviour. The test now uses a 600 s idle limit.
- **Run 4:** all pass.
- **Full regression under `-race`:** a single 182 s run of all 17 tests passes, including a second
  S4.3 pass and S2, S3 and S4.2. No containers were left.

## Limits

- **One Docker host.** The Docker provider stands in for a GPU provider; the Modal adapter is
  S4.5.
- **Short timings on CPU.** Echo starts in under a second, so real model load times (minutes)
  will lengthen queue waits. Queue timeouts and `min_warm` must be set from measured cold
  starts (S4.4).
- **Reactive only.** The scaler reacts to waiting sessions; there is no prediction. Scale-down
  removes one replica per pass.
- **Budget cap.** The cluster allocation cap is a count, not a dollar bound. Translating spend
  into it comes with S4.4's cost measurement.
