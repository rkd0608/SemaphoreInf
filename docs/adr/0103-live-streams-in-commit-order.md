# ADR-103 — Live event and log streams in commit order

Accepted, 2026-11-19 ([Plan 22](../plan/22-mvp-backend-and-providers.md) P22-A3, P22-A6;
Plan 18 LOG-01, LOG-02). Builds on [ADR-101](0101-clickhouse-for-console-time-series.md),
[ADR-102](0102-console-read-api.md) and [ADR-067](0067-diagnostics.md) (app output is opt-in
and untrusted).

## Context

The console's Live view and `sema-app logs --follow` must show changes within two seconds and
survive a reconnect, including through another API instance, without gaps or repeats. A row's
sequence number is taken at insert but becomes visible at commit, so "everything after ID N"
misses a row that commits late (ADR-101). Modal streams a running app's output to the terminal
and dashboard live; ours today is a periodic snapshot of the last 200 lines.

## Decision

**One cursor rule for both streams.** Each streamed row records the transaction that wrote it
(`xid xid8 DEFAULT pg_current_xact_id()`). A reader takes, in one statement, the rows after its
cursor `(xid, id)` whose `xid` is below the snapshot's `xmin`: every transaction below `xmin`
has finished, so those rows are final and no later commit can land behind the cursor. When a
read returns less than a full page, the cursor advances to `(xmin, 0)`. The cursor is the SSE
event ID, and a heartbeat carries it too, so a reconnect resumes exactly where the client was,
on any API instance. The cost: an open transaction holds the stream back until it ends;
transactions here are bounded by their timeouts.

**Gaps are reported, never hidden.** Pruning records the highest transaction it removed; a
cursor at or below it gets an explicit `gap` event before anything else.

**Server-sent events**, `text/event-stream`:
- `GET /v1/orgs/{org}/events/stream?app=` (`apps:read`): outbox events, projected as in ADR-102.
- `GET /v1/orgs/{org}/apps/{app}/logs/stream` (`logs:read`, so an app-scoped key can follow its
  own app): app output lines.
- `Last-Event-ID` (or `?cursor=`) resumes; without it, `?since=` seconds (at most an hour)
  replays recent rows, bounded in count, then follows.
- Polled every 500 ms; a heartbeat every 15 s; authorization rechecked every 30 s (a removed
  member or revoked key is cut off); a stream lives at most 30 minutes, then ends with `end`
  and the client reconnects; a write that cannot complete in 10 s closes the stream, so a slow
  reader never holds server memory.

**App output capture (A6).** The worker agent follows each replica's container output with
timestamps and sends it in batches (at most 256 lines and 32 KiB, so a fully escaped batch
stays under the agent API's body limit, every half second), each
numbered per replica and process incarnation, and retried with the same number until stored.
- The store keeps a batch only for an agent that owns the replica in its current epoch, for an
  organization app with output turned on (ADR-067); otherwise it answers "off" and the agent
  pauses for a minute. A repeated number is accepted and ignored.
- Lines are redacted for credentials, cut to 8 KiB, cleaned of invalid UTF-8 and NUL.
- Limits with loss markers: the agent queues at most 2,000 lines per replica and drops beyond
  that, counting them; the store keeps at most 1 MiB per replica per minute and stores a
  loss-only batch for the rest. Readers see `dropped` counts where lines were lost.
- Retention follows the app's output setting (1–720 hours); turning output off deletes it.
- Secret-bearing local containers are still not captured, as before.
- Platform events and app lines never mix: separate tables and streams.
- A batch the API does not take after five tries, or refuses as invalid, is counted as dropped
  in the next one; a batch that was in fact stored before its reply was lost is then counted
  twice, which overstates loss rather than hiding it.
- Followed today: Docker app replicas (the path that already captured output). The contained
  fleet agent captures no output yet.

**CLI:** `sema-app app logs --org O --name A --follow` prints replayed then live lines and
reconnects with the last event ID; `--since` sets the replay window.

## Consequences

- The Live view and log following work through any API instance and after a dropped network.
- One long transaction delays both streams; this is visible as stream lag, not data loss.
- Polling costs one indexed query per open stream per half second; LISTEN/NOTIFY can replace
  the timer later without changing the cursor rule.
