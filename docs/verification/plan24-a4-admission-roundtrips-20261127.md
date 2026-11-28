# Plan 24 A4: admission in 6 round trips instead of 19 (local) — 2026-11-27

Local only: no cloud, no paid run, nothing deployed. Part of
[plan 24](../plan/24-session-path-and-recycle.md) workstream A.

## Measured locally

`TestPgGrantAdmissionRoundTrips` attaches a pgx tracer to a fresh gateway's pool. It counts
each statement sent on its own (BEGIN and COMMIT included) and each pipelined batch as one round
trip. It warms the gateway with one admission, then counts the next one.

| | Round trips | Statements |
| --- | --- | --- |
| Before (same test, unchanged code) | 19 | 19 |
| After | **6** | 18 |

At ~1.3 ms per in-region RDS round trip, 13 fewer round trips should save about 15–20 ms of the
~25 ms admission estimate. That is an estimate: the bench measures it on the next paid run
(the `admission` setup stage).

## Change

1. **Serving-spec cache** (`pkg/directory/appdir/serving_cache.go`): each app's serving record
   and parsed spec stay in gateway memory for up to 30 s, with at most 4096 apps. Serving a stale
   entry is safe. Every admission transaction re-reads the registry row under a share lock and
   refuses a digest, state or tenant that no longer matches. The gateway then drops the entry
   and reads it fresh. A cached record that would refuse this tenant is never trusted either; it
   is re-read instead.
2. **No `RemoveWaiter` on the grant success path.** The admitting transaction already deleted
   that grant's waiter row (`DELETE FROM app_waiters WHERE grant_hash=$1`), so the old deferred
   delete was a redundant round trip. An admitted non-grant session's demand waiter is removed in
   the background. A refused request still removes its waiter **before** answering, as before,
   so a departed request never stands ahead of later arrivals.
3. **Pipelined admit transaction** (`pkg/directory/appdir/admit_pipeline.go`). The same
   statements run, in the same order, with the same locks. Only the transport changes:
   - Batch 1, before the pick: member fence, organization share lock, registry share lock,
     revision state, grant lock, session limits (locked in org-then-app order), held count,
     older-waiter check.
   - The replica pick stays alone. It takes a `SKIP LOCKED` row lock, which must never be taken
     speculatively, because a concurrent admitter would then skip that replica.
   - Batch 2, after the pick: hold the slot, insert the session, the grant members-live check,
     consume the grant, the session revision, delete the grant's waiter.
   - The quota and queue paths and WebRTC attachments are unchanged sequential statements.

**Why the held count stays a separate statement.** Each statement in a batch still runs
separately on the server, with its own READ COMMITTED snapshot taken after the locks before it.
The held count must see sessions committed by a concurrent admitter it waited for on the limits
lock. Folding it into the limits statement would take the snapshot before that wait and could
overrun a quota. It is now guarded by `EXISTS (limit)` so it costs nothing without a limit, as
before.

**One behavioural difference.** When an early check refuses (fenced gateway, revision changed,
paused app, missing organization), batch 1 has already taken the grant and quota-row locks.
They are held only until the immediate rollback, in the same order as before, so this adds no
new lock ordering. The extra work happens only on those refusal paths.

`lockGrant`, `applyGrantPolicy`, `olderWaiter` and `consumeGrant` were only used by `admit`.
They are replaced by the SQL constants with their comments; the SQL text is unchanged except for
the held-count guard.

## Not done in A4

- The plan's single-statement admit (CTE / SQL function). Pipelining gets most of the saving
  without moving the admission rules into SQL; revisit only if the bench says it is needed.
- `resolveGrant` and BEGIN are still their own round trips.
- The non-burstable RDS class for the bench (fairness rule 4) is an infra change for the next
  paid run's freeze, not code.

## Gates (exit codes)

- `go build ./pkg/... ./cmd/...`, `go vet ./pkg/directory/appdir`: 0.
- `TestPgGrantAdmissionRoundTrips` before the change: 1 (19 > 6, the intended failing test).
  After: 0 (6 round trips). Jobs `plan24-a4-baseline` and `plan24-a4-rt`, both settled.
- `go test -race -count=1 ./pkg/directory/appdir ./pkg/appapi ./pkg/gateway ./pkg/ingress ./cmd/sema-app`
  against loopback PostgreSQL 17.11 and MinIO (job `plan24-a4-pg`, cleanup confirmed and
  settled): every package passed except appapi's `TestPgHostedArtifactUploadOnMinIO`. That is
  the same pre-existing failure as in the A3 run: the fixture never applies migration 0073
  (`create_issued_at`). The rest of appapi passed, including the grant, quota and waiter tests.
- `TestServingCacheExpiresDropsAndStaysBounded`: 0.
- The Docker and compiled-worker end-to-end tests and golangci-lint were not run.
