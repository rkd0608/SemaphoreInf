# 19 — Web console (control desk)

Selected by the user on 2026-11-15. This supersedes the "deferred" status of the console in
[plan 15](15-web-console-and-live-logs.md) and plan 18's CONSOLE-01/02 for the scope below. The
code lives in [`console/`](../../console/README.md). Plan 15's live-log path (LOG-02) and the
Session Economics screen stay later work.

The console is where a team manages its organization on Semaphore: which apps are serving, what
changed, what failed, what was used, and who has access. It is a client of the existing
organization API (`/v1/orgs/...`, ADR-058 onward). It adds no new authority: every read and write
goes through the same permission, audit, drain and cleanup paths as the CLI.

## 1. Features

| Area | What a user does there | Backend it uses | State |
| --- | --- | --- | --- |
| **Overview** | See the organization at a glance: live sessions, ready and starting replicas, slot use, usage for a window, apps needing attention, recent changes. | `GET apps`, `GET usage/report`, `GET audit` | Built |
| **Apps** | List apps with traffic phase, revisions, replicas, open sessions and free slots. | `GET apps` (cursor paged) | Built |
| **App → Overview** | Status, session endpoint, active and desired revision, resolved image, pause / resume / suspend. | `GET apps/{app}`, `POST apps/{app}/{pause,resume,suspend}` | Built |
| **App → Deployments** | Deployment history; promote or cancel a staged candidate; roll back to a revision; read a startup failure and its output tail. | `GET deployments`, `POST deployments/{op}/{promote,cancel}`, `POST revisions/{rev}/rollback`, `GET revisions/{rev}/startup-log` | Built |
| **App → Logs** | Per-replica output snapshots with their capture time. Labelled as snapshots, not a live tail. | `GET apps/{app}/logs` | Built |
| **App → Diagnostics** | Platform event timeline and failed start / recycle reports. App output is shown as untrusted plain text. | `GET apps/{app}/diagnostics` | Built |
| **App → Settings** | App-output retention (opt-in, 0–720 h). | `GET/PUT apps/{app}/app-output` | Built |
| **Usage** | Pick a UTC window; see sessions, minutes, durations, end reasons, per-app and per-revision split, the session table; download the CSV. | `GET usage/report`, `GET usage/report.csv` | Built |
| **Team** | Members and roles, invitations (create, resend, cancel), remove a member. | `GET members`, `PUT members/{s}/role`, `DELETE members/{s}`, `invitations` routes | Built |
| **API keys** | Issue a scoped key (shown once), rotate with overlap, revoke; see expiry and last use. | `keys` routes | Built |
| **Audit log** | The last 100 recorded actions with actor, target, result and request ID. | `GET audit` | Built |
| **Settings** | Rename the organization; archive it (owner only, typed confirmation, shows drain progress). | `PATCH orgs/{org}`, `POST/GET archive` | Built |
| Deploy from the browser | Stage a new revision from an app spec. | `POST deployments` needs a resolved digest and image proof the CLI computes | Later: stays in the CLI |
| Secrets | Create a secret version; disable one. | `secrets` routes (write-only values) | Later |
| Live log tail | Follow output as it happens. | LOG-02 (SSE stream), not built | Later |
| Session Economics | Cost and revenue per session, sessions per GPU. | Needs cost data per session | Later |

Roles drive what is shown. `viewer` reads apps, logs and usage; `developer` also deploys and
controls traffic; `admin` also sees and manages the team, API keys and the audit log (the API
limits those reads to admins and owners); `owner` also renames, transfers and archives. The console hides controls a role
cannot use, but the API decides: a hidden button is a convenience, never the check.

## 2. Metrics

The API has no time-series endpoint, so the console computes metrics in the browser from two
sources and says which one each number came from.

**Live (from `GET apps`, refreshed every 5 s):**

| Metric | Definition |
| --- | --- |
| Live sessions | Sum of `open_sessions` across apps. |
| Ready / starting replicas | Sum of `ready_replicas` and `starting_replicas`. |
| Slot use | `open_sessions / (open_sessions + available_slots)`. Shown as "no capacity" when the denominator is 0. |
| Apps needing attention | Apps that are suspended, draining, waiting on cleanup, have a desired revision that is not active, or have no ready replica while serving. |
| Live trend | The values above sampled while the page is open. It is labelled "since you opened this page" because nothing is stored. |

**Settled (from `GET usage/report` for the chosen UTC window, at most 31 days):**

| Metric | Definition |
| --- | --- |
| Sessions, session-minutes | The report's own totals. Never re-summed for display, so the page equals the CSV. |
| Sessions and minutes per day | Sessions grouped by the UTC day of `ended_at`, the same rule the report uses to assign a session to a window. |
| Duration p50 / p95 / mean | Over `session_minutes` of settled sessions (nearest-rank percentiles). |
| Peak concurrency | Largest number of overlapping `[started_at, ended_at)` intervals among settled sessions. Excludes sessions still open. |
| End reasons | Share of sessions per `end_reason`. |
| Never connected | `unconnected_count` and its share of all admissions (`unconnected / (sessions + unconnected)`). Zero minutes; shown apart from the totals. |
| By app, by revision | Sessions and minutes grouped by `app` and `revision_id`. |

Not shown, on purpose: latency (first response, admission time), reconnects, GPU health and cost.
They exist only as operator Prometheus series (ADR-066) with no tenant-scoped API. Section 4
lists what the backend needs to expose before the console can show them.

## 3. How it works with the backend

```text
Browser (React SPA, static files)
   │  same-origin fetch, JSON envelope {ok, data, error}
   ▼
Hosted:  ingress ── /v1/*  → sema-app API   (cookie __Host-sema-session, Origin check on writes)
                 └─ /*     → console static files
Local:   Vite dev server ── /v1/* proxy → sema-app API on loopback
                            (adds Authorization from SEMA_CONSOLE_TOKEN; the browser never holds it)
Demo:    in-browser fixture transport, no network (npm run demo)
```

- **One client, three transports.** `console/src/api/client.ts` owns the envelope, errors and the
  request ID. Every response is validated with a schema before the UI uses it, so a backend
  change shows as a clear "unexpected response" error and not a blank page.
- **Hosted sign-in** reuses the OIDC browser session: an unauthenticated user is sent to
  `/v1/auth/login`; the API sets the `HttpOnly`, `Secure`, `SameSite=Lax` cookie. Writes carry the
  browser's `Origin`, which the API compares to its configured origin. This is why the console
  must be served from the API's origin. No token is ever stored in browser storage or a URL.
- **Local use** follows plan 15: the credential stays in the dev server's process environment.
  The dev server binds to loopback.
- **Freshness.** Status polls every 5 s and pauses when the tab is hidden. Each panel shows when
  it last loaded and keeps the last good data visible, marked stale, if a refresh fails.
- **Large windows.** The report refuses more than 1000 sessions (HTTP 422). The client splits the
  window in half and merges, to a bounded depth, then asks the user to narrow by app.
- **Writes.** Deployment actions send an `Idempotency-Key`. A 202 is shown as "in progress" and
  the page keeps polling. Destructive actions need a typed confirmation. Key and invite tokens are
  shown once and never cached.
- **Untrusted text.** Logs and failure output render as plain text only.

## 4. Backend work the console needs next

These are gaps, in suggested order. None blocks the local console.

1. **Serve the console from the API origin in STAGE-01.** Route `/v1/*` to the organization API
   and serve the versioned console build from a static target at the same HTTPS ingress. Serve
   the SPA entry point for console routes and set a Content-Security-Policy on its HTML. Verify
   browser sign-in and writes under that origin. The browser OIDC callback should return to `/`
   after setting the session cookie. Today it redirects to `/v1/auth/session`.
2. **Tenant time series**: a bounded endpoint for sessions, minutes and admissions denied per
   interval, so charts do not depend on the 1000-session report limit.
3. **Open sessions list** per app (ID, replica, started at, transport) and an end-session action.
4. **Tenant-readable limits**: session and fleet limits are operator-only today, so the console
   cannot show how close an organization is to them.
5. **Quality metrics per app**: first-response and admission-time percentiles, setup failures and
   denied admissions, scoped to the organization.
6. **Live logs** (LOG-02) and **secrets listing** (names and versions, never values).
7. **Audit paging and filters**; the endpoint returns only the last 100 events.

## 5. Verification

Unit tests cover the metric definitions, the response schemas, the client's error and
window-splitting behaviour, role rules and the dev-proxy guard. The console was exercised in a
browser in demo mode, and a code review against the Go handlers was applied (rollback eligibility,
admin-only reads, per-app key scopes, one-time secret handling).
The local console passed against the compiled API and PostgreSQL on 2026-11-15. The owner saw
an active Docker echo worker and seven settled sessions. A second organization could neither
open the first organization's console route nor read its app, logs, or usage through the API
client. Hosted access is tracked in CONSOLE-02. [Verification](../verification/local-web-console.md)
