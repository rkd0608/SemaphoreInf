# Plan 26 M2 / Q-008: worker-kill "loses 2 of 32 sessions", analysis and decision, 2026-11-29

Offline analysis of saved run evidence. Status: **decided by the user on 2026-11-29: approved,
including the RS-01 change.** The RS-01 change is below; no runtime code changed.

## What the failing check says

RS-01 (`worker-kill`, `infra/localstack/workloads.py`) kills one of two workers 10 s into a
40-session load and requires every session "requested after the fault" to be served. It has
failed every hosted run with two `disconnected: connection_lost` sessions.

## What the saved runs show

| Run | Load start (UTC) | Failed attempts | Requested | Admitted | Ended together at | Received |
| --- | --- | --- | --- | --- | --- | --- |
| suite `vv74L1`, 2026-11-18 | 18:33:13.91 | #8, #10 | 26.40, 26.47 | 26.56, 26.64 | 27.40 | 3, 2 echoes |
| R2 `1lq55l`, 2026-11-21 | 14:52:25.05 | #8, #9 | 37.65, 37.65 | 37.87, 37.92 | 38.20 | 1, 0 echoes |

(R5 failed the same way; its client report is not in `dist/`.)

In both runs:

- the kill was requested about 10 s into the load (after deploy and status reads);
- the two failed sessions were **admitted and upgraded 1 to 3 s after the kill request**, exchanged
  data, and were cut **at the same instant**, under a second later;
- the campaign review joined both R2 failures through usage to one replica
  (`...-e1-r1`); the saved reports predate recording the victim's replicas, so they cannot show
  that this was the victim's replica, but two sessions on one replica cut simultaneously is the
  signature of that worker dying;
- every other session, including those that waited up to ~49 s for the replacement, was served,
  and usage was clean.

## Reading

An EC2 terminate (or any abrupt worker loss) is not instantaneous: the VM keeps serving for a
few seconds after the API call, its lease is still valid, and the gateway rightly admits to it.
Nothing in the platform can know a healthy-looking worker is about to vanish. Sessions on it when
it dies are lost, and for a black-box app this is inherent: the platform does not understand the
app's protocol, so it cannot move a live session (ADR-093 reroutes only sessions that never
connected). The check counts them as "after the fault" only because it buckets by the time the
kill was **requested**, not the time the worker **stopped serving**.

So this looks like a measurement error in RS-01, not a platform defect. The real properties to
hold are: losses happen only on the dead worker, they end explicitly and are billed only up to
the last moment the platform could vouch for them, and nothing requested after the worker
stopped serving fails.

## Decision (approved 2026-11-29)

1. **Accept** in-flight losses on an abruptly lost worker as inherent to the black-box tier.
   Each must end explicitly (`1014 upstream_disconnected`) and be metered only to its last
   vouched moment. They are reported, not hidden.
2. **Change RS-01** (harness only, `infra/localstack/workloads.py`):
   - bucket by when the victim **stopped serving** (the earliest loss on a victim replica,
     falling back to the kill acknowledgement), not the kill request;
   - report sessions lost on the victim's replicas as a separate `in_flight_lost` count;
   - **fail** on any loss on a surviving replica, any loss without an explicit end or with
     usage past its loss, or any failure of a session requested after the victim stopped.
3. **No runtime change.** Graceful stops (scale-down, provider notices) already drain; an
   abrupt one cannot be anticipated.

## What would change the reading

If a hosted run with the current harness (which now records `kill_acknowledged_at`, the victim's
replica IDs and generations, and failures joined to usage) shows a loss on a **surviving**
replica, or a session admitted to the victim **after** it stopped serving, that is a real
platform defect and the decision above does not cover it.

## The RS-01 change (made 2026-11-29 after approval)

`infra/localstack/workloads.py`, harness only:

- `victim_stopped_at`: the lost worker stopped serving at its first lost session's end (usage
  joins it to a victim replica), else at the kill acknowledgement. It is recorded as
  `fault.victim_stopped_at`.
- `judge_worker_kill`: a loss is **in flight** when usage places it on a victim replica, it was
  settled, and its usage ended within 5 s (`FAULT_USAGE_SLACK_S`) of the client's loss. Anything
  else is **unexplained**, with its reasons (`not on the lost worker`, `never settled`, `billed
  past its end`). The result is `fault_in_flight` in the run outcome.
- The checks are now "only sessions live on the lost worker were lost, each settled and billed to
  its end" and "sessions requested after the lost worker stopped serving are served";
  `settle_checks` buckets from the stop time.

| Check | Result |
| --- | --- |
| `infra/localstack/tests/test_worker_kill_judgement.py` (5 tests, R2 timings as fixtures) | pass: R2's two losses judge as in flight and the after bucket is clean; a survivor loss, an unsettled loss, an over-billed loss and a post-stop failure each fail |
| `pytest infra/localstack/tests` | 218 pass |
| A local or hosted `worker-kill` run with the new check | **not run** (needs a sign-in and the ports the J7 rehearsal stack holds) |

The 5 s slack is a judgement, not a measurement; the next run's `fault_in_flight` gives the real
gap between the client's loss and settlement.

**2026-12-01 local follow-up:** the [compiled-CLI counterpart](plan28-rs01-load-20261201.md)
passed both dial/link arms using this judge and the 40-session workload shape.
Each had two explicit in-flight victim losses, no unexplained losses and 32
successful post-stop requests. Actual billing gaps were at most 13.892 ms.
The authenticated-stack `worker-kill` entry point and hosted provider timing remain open.
