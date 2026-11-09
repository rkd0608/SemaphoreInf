# ADR-061: Session-demand scaling through the allocator

- **Status:** Accepted 2026-11-08. This is plan 13 task S4.3, approved by the user: "Yes, start
  S4.3".
- **Builds on:** ADR-059 (allocator ledger) and ADR-060 (shared control plane, remote agents).

## Decision

1. **One allocation is one container with one contained agent.** The allocator creates a
   provider container per allocation and gives it a fresh agent token bound to the allocation
   ID. The agent joins with that same ID, so replica rows link back to their allocation without
   a mapping table. The allocator revokes the token when it releases the allocation.

2. **Demand is recorded durably.**
   - When a gateway cannot admit a session, it records a **waiter** (app, gateway, expiry)
     while that session waits.
   - It deletes the waiter on admission or timeout. The expiry bounds crash leftovers.
   - The queue wait is the gateway's declared queue timeout, and the client is refused after it.

3. **The scaler is a controller loop.** It holds the fenced controller lease and reconciles the
   allocator every tick. For each active app it computes:
   - `needed = held sessions + live waiters`;
   - `replicas = ceil(needed / sessions_per_replica)`;
   - `desired = clamp(max(min_warm, replicas), 0, max_replicas)`.

   Supply is the set of allocations not being terminated, including ones still loading or with
   an unknown create result. Loading capacity is therefore never double-counted, and an
   ambiguous create can never push the fleet past `max_replicas`.

4. **Scale-up** allocates the difference, up to `max_replicas` and a cluster-wide allocation cap
   that the operator sets as the budget bound.

5. **Scale-down only removes empty capacity.**
   - When supply exceeds what is wanted and **no session is waiting**, the scaler picks a
     replica that has been `ready` with `held = 0` for at least the idle period.
   - It retires the replica atomically: the `ready`-and-empty check and the state change happen
     in one statement, so admission can never race it.
   - Only then does it release that replica's allocation.
   - Live sessions are never terminated to scale down.

6. **Failure handling:**
   - An allocation whose agent never registers a replica within the app's startup timeout, or
     whose replicas are all lost or failed, is released and does not count as supply.
   - An allocation for a deleted app, or an old version, is released once its replica is empty.

## Scope

- **In S4.3:** waiters, the scaler, a Docker provider so the proof uses real containers, and a
  `controller` command.
- **Not in S4.3:**
  - predictive scaling;
  - more than one region or GPU class;
  - the Modal adapter (S4.5);
  - packing beyond the declared sessions per replica.
