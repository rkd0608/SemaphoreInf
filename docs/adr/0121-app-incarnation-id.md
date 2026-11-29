# ADR-121 App incarnation ID, so a deleted app's name can be reused

Status: **accepted** 2026-11-29 by the user: option B, and a deleted app's secret versions are
disabled and erased. **Built locally the same day**
([evidence](../verification/plan26-pending-items-20261129.md#adr-121-app-incarnation-id)). As built,
history reads use the end of the latest earlier incarnation of the name as the boundary. An app
never reused keeps all its history. The directory keeps issuer rows for existing grant references
and revokes their keys. The user decided that a deleted app's name becomes reusable
once its delete completes, and that an app ID must come first so old and new history stay
apart (Plan 26 J3c follow-up). This ADR chooses how.

## Context

An app is identified only by its name. `app_registry.app` is the global primary key (names form
the session URL), and about 23 tables key on the name alone or on (organization, name):

- **Per-app settings:** revision state, secret bindings and **secret versions**, session limits,
  **session issuers and app-bound service keys**, output retention, app fleet limits, placement
  blocks, cost budgets, artifact preparation, cache volumes.
- **History:** sessions, usage, session timing, revisions, deployment operations, log batches,
  events (shipped to ClickHouse), worker replacements, audit (target is the name).
- **Runtime:** replicas, allocations, waiters, grants: all empty once a delete completes (J3c
  waits for that).

Today a deleted app's settings are inert only because `app_registry.state='deleted'`.
**Recreating the name would revive them for the new app**: the old app's `sessions:mint` keys
would mint grants again (`app_session_grants` joins on an active registry row), and its secret
versions would be bindable and readable by the new app. Reuse is unsafe until that is fixed,
whatever is chosen for history.

## Options

**A. An `app_id` column everywhere.** Add `app_id` to app_registry and to every per-app and
history table, backfill from the registry, and filter every read and write by it. Exact, but
touches ~23 tables and most queries in `appdir`, plus ClickHouse event schemas. Large, and every
missed query is a cross-incarnation leak.

**B. An incarnation record plus retirement at delete (recommended).**

1. **`app_incarnations(app_id PK, org_id, app, created_at, deleted_at)`.** A new `app_id`
   (`app_<hex>`) is written when an app is first deployed and on every recreation; `deleted_at`
   when its delete is confirmed. The current incarnation's ID is also stored on `app_registry`
   and returned by the API and console schemas. New app lifecycle audit entries and app events
   record the ID.
2. **Retire, don't keep, the old app's settings when the delete is confirmed** (in
   `finalizeOrgAppDelete`, same transaction): revoke every service key bound to the app (mint,
   end and read keys), delete its secret bindings, session limits, output
   setting, app fleet limits, placement blocks and cost budgets, and **disable and erase its
   secret versions** (sealed values cleared; the version rows stay for audit). The revision
   state row is kept with `deleted_at` until reuse, then replaced.
3. **History is separated by the incarnation's time window.** A delete completes only when no
   session, replica or allocation remains, so an old incarnation's rows all end before
   `deleted_at`, and a new one's begin after its `created_at`. History reads (sessions, usage,
   revisions, deployments, logs, diagnostics, timings, console charts, usage export) filter by
   the preceding incarnation's `deleted_at`. The usage export resolves each row's `app_id`
   from those same boundaries.
4. **Reuse** (`DeployOrgApp` on a name whose app is `deleted`, same organization): allowed only
   when the delete is confirmed and the platform repository is removed (or no platform registry
   is configured), never across organizations. Cleanup claims the retired incarnation while
   removing its repository so concurrent sweeps cannot act on a reused name. Reuse clears
   residual settings, assigns the new incarnation to the registry row, and creates fresh revision state.

B adds one identity table and limits most history changes to read filters. Option A also
requires retiring the old app's settings.

## Consequences (B)

- An old app's keys and secrets can never reach a new app of the same name; this also closes
  the gap for apps that are deleted and never reused.
- History reads gain one filter; a read that misses it shows the old incarnation's rows too
  (visible, not a security leak: same organization, and keys and secrets are already retired).
  A test per read path checks it.
- ClickHouse analytics keyed by name are separated by time; new events also carry `app_id`.
- Option A remains possible later; the incarnation table is its first step.

## Acceptance (local)

1. A recreated app gets a new `app_id`; the old one's ID stays in history and audit.
2. The old app's `sessions:mint` key, read keys and secret versions do not work for the new app
   (and stop working at delete confirmation even without reuse).
3. Sessions, usage, revisions, deployments and logs of the old incarnation do not appear under
   the new one; the usage export carries the right `app_id` for each.
4. Reuse is refused while the delete is unconfirmed or the repository is not yet removed, and
   across organizations.
