# ADR-068: Settled usage export and its billing treatment (OPS-01)

- **Status:** Accepted 2026-11-15 for the platform; the billing treatment in "For the pilot to
  confirm" is **proposed**, to be confirmed with the named pilot before any invoice (OPS-01).

## Decision

1. **One settled record per session.** Usage rows are inserted once, keyed by session ID, in
   the same statement that ends the session (`ON CONFLICT DO NOTHING`), so repeated sweeps and
   replays change nothing. Only the session's current owner (agent or gateway epoch) can end
   it; a superseded owner is fenced (CORE-01e/f).
2. **What a record carries.** Organization, app, revision, replica, connected start, end, end
   reason and minutes. The revision is the one the session's replica ran.
3. **Attribution.** A session belongs wholly to the window containing its end time. Windows are
   half-open UTC `[from, to)`, at most 31 days, at microsecond precision. JSON and CSV come from
   one ordered read, with the same records and totals.
4. **Sessions that never connected.** An admission that ended before connecting (for example
   `handshake_failed`, `attach_timeout`, `relay_setup_failed`) bills nothing. The export lists
   it as a diagnostic (`unconnected` in JSON; `record_type=unconnected` in CSV, with
   `session_count` and `session_minutes` 0), never in the totals.
5. **CSV compatibility.** `org_id` and `revision_id` are appended as the last columns, so
   existing column positions stay fixed.
6. **CLI.** `sema-app app usage --org ORG --from T --to T [--name APP] [--csv]` reads the export;
   without a window, `app usage` keeps the paged view.

## For the pilot to confirm (current treatment)

| Case | Current treatment |
|---|---|
| A session crossing a window boundary | Billed wholly in the window of its end time |
| Client disconnect, idle timeout, maximum duration | Billed from connected start to the end |
| Gateway lost | Billed to the gateway's last confirmed lease renewal |
| Replica lost | Billed to the end recorded when the directory settled the lost replica |
| Never connected | Not billed; listed as a diagnostic |
| Reconnect within the grace period | Not yet possible: a dropped client ends its session. CORE-04 keeps one record including the grace |

OPS-01 is checked only after CORE-04 lands and the pilot confirms this table.

## December 14 update: bounded pages and completed CSV downloads

The post-M0 remediation authorizes explicit JSON `page=1` / `cursor` reads. Page totals are
summed only on complete traversal; the console follows all pages. CSV uses the same bounded
reads and spools a complete private temporary file before responding, with a one-minute and
128 MiB bound. Each page reauthorizes the caller. Keyset traversal is a live view; concurrent
late settlements behind the cursor require refresh, rather than implying a frozen cross-request
snapshot. Legacy unpaged JSON retains its 1,000-row limit.
[Implementation, local evidence and limits](../verification/post-m0-remediation-20261214.md).
