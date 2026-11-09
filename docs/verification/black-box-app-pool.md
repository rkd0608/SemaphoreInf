# Black-box warm pools and scaling — B4 local evidence, 2026-11-07

## Delivered behavior

`appcontrol.Controller` now optionally owns a bounded pool of managed replicas.
The gateway command uses this pool by default for containers; B3's fixed-replica
composition remains available to the explicit single-process development path.

- **Warm startup:** `Start` waits for `min_warm` healthy replicas before the gateway
  starts serving. With `min_warm=0`, it allocates nothing until a session queues.
  The floor is a target for loaded replicas, including busy ones; it is not a
  promise of that many spare session slots throughout concurrent recycling.
- **Demand:** queued sessions trigger asynchronous starts when ready or pending
  capacity cannot serve them. Starting and stopping owners count against the
  bound. No session is admitted until its own replica is healthy. Cancelled
  demand is removed atomically, preventing a granted request from being counted
  again as queued demand.
- **Idle scale-down:** idle surplus replicas are removed after a configurable
  interval (`--scale-down-after`, default one minute). Selection is atomic with
  admission and never removes a held, starting, draining, recycling or failed
  replica. The ready floor is preserved during idle removal. Zero-warm pools can
  return to zero. Queued demand prevents idle removal.
- **Identity:** fixed allocation slots and advancing generations preserve live
  session receipts during pool changes. Removed allocation indices can be reused
  only after confirmed cleanup; live sessions are never moved or reindexed.
- **Ownership:** lifecycle workers are joined at shutdown. A failed start retains
  its returned owner; failed removal retains the allocation; release or metering
  quarantine remains intact. Any quarantine pauses automatic scaling, rather than
  retrying uncertain work or repeatedly provisioning replacements. Pool shutdown
  refuses to interrupt live admitted traffic, so the command closes/joins its
  gateway first, then closes every owned runtime. Ended sessions with failed usage
  do not prevent physical cleanup, but shutdown still reports their unsettled usage.
- **Allocation:** the command assigns a distinct loopback host port per pool slot.
  GPU apps require operator-supplied, distinct device IDs for
  `max_replicas * gpu.count`; each index receives its disjoint group. The pool
  does not procure GPUs, overlap devices or change a model command. Direct CPU
  development commands require `max_replicas=1`; containers supply port mapping
  for actual scaling.
- **Management:** `/usage` now includes owned, ready, starting and removing counts
  as well as held/queued/draining/failed counts. Operator `/recycle` refuses if
  any allocation is busy, starting, removing or quarantined; otherwise it recycles
  the loaded idle replicas through the same admission authority.

The existing bounded session queue remains intentionally brief (two seconds by
command default). A cold start taking longer can cause a clear capacity refusal;
the bounded owned startup continues for later requests. The warm target is the
way to avoid that cold-start wait, not an unlimited connection queue.

## Observed CPU Docker proof

`TestDockerWarmPoolScalesAndPreservesPinnedSession` passed using real local Docker:

1. The declared warm replica was healthy before gateway serving began.
2. A first WebSocket stayed pinned while a queued second session caused a second
   container to start and become ready.
3. Both sessions exchanged application bytes, and a third acquisition could not
   exceed the two-replica bound.
4. Closing the second session recycled its container; once idle, the surplus
   container was removed. The first session still echoed bytes afterward.
5. Closing the first session restored the ready floor of one, usage contained both
   sessions, and shutdown reaped the remaining owner.

Unit tests also prove startup admission gating, zero-warm cold start/return to
zero, stable identity across index reuse, retained failed starts/removals without
blind retries, live-session shutdown refusal, joining cancelled startup workers,
and physical cleanup plus an error for unsettled usage. Operator allocation tests
validate port bounds and non-overlapping GPU groups without starting any GPU.
The command composition test uses the new pool adapter with a real CPU echo process.

## Observed cancellation failure and correction

An intermediate affected-suite run failed in the command shutdown test. Cancelling
its authority interrupted a restart's stop step (`stop engine: context canceled`);
subsequent cleanup reported `signal engine group: operation not permitted`. A local
process check found no leaked echo child. A separate reaped-group signal diagnostic
returned the usual ESRCH, so the exact OS EPERM was not independently isolated.

The supervisor now completes an initiated stop under its own bounded cleanup
context. Cancellation still prevents baseline reuse/relaunch; it cannot abandon
process retirement halfway through. Cancelled start/launch paths also refuse to
spawn. A regression asserts confirmed stop and no relaunch on cancelled restart;
the previously failing command composition passed three focused repetitions,
then passed in the full suite. This is a platform lifecycle correction, not an
engine patch or a new GPU release qualification.

## Verification and scope

Passed:

- `go test -race ./...`.
- `go vet ./...`.
- `SEMA_TEST_DOCKER=1 go test -race ./pkg/appcontrol -run '^TestDockerWarmPoolScalesAndPreservesPinnedSession$' -count=1 -v`.

The actual Docker pool case was repeated after the cancellation correction.
Short test-only idle/reconcile intervals and a ten-second test admission queue make
cold-container lifecycle checks executable; the command defaults remain one-minute
idle removal, one-second reconciliation and a two-second session queue.

This meets B4's **local CPU** warm/readiness/demand-scale/idle-reap criterion.
The authority is still single-process and in memory, with an end-record usage
journal. It is not distributed ownership, crash recovery, multi-tenant isolation,
cloud provisioning, GPU scaling or a real model qualification. Other gateway
transports and the second-stack model example remain open. No GPU or cloud run,
authorization claim or spend occurred; reserved compute stays $150.143333
(not billed spend). B5's real model proof is next and needs fresh authorization.
