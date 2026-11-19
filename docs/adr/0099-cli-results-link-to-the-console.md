# ADR-099 — Every CLI result links to its console page

Accepted, 2026-11-18 (user direction, [Plan 21](../plan/21-hosted-product-experience.md) P21-2).
Related: [ADR-096](0096-console-served-by-the-api.md), [ADR-098](0098-cli-sign-in-through-the-console.md).

## Context

The console lives on the API's origin (ADR-096), but nothing the CLI prints leads there. Modal
ends `modal deploy` with "View deployment: https://…": the terminal is where you act, the
dashboard is where you look. Our CLI prints the API's JSON reply on stdout in both output
modes, and scripts parse it.

## Decision

- **After a successful organization command, the CLI names the one console page for it**, on
  the same origin as `SEMA_API_URL`:

  | Command | Page |
  | --- | --- |
  | `app deploy --org`, `deployment …` | the app's deployments |
  | `app status`, `app pause`/`resume`/`suspend`, `session grant`/`end` | the app |
  | `app list` | apps |
  | `app logs`, `app diagnostics`, `app output` | the app's logs, diagnostics, settings |
  | `app usage` | usage |
  | `org create` | the new organization (its ID from the reply) |
  | `org list` | the console's start page |
  | `org members`, `member-role`, `member-remove`, `transfer-ownership`, `invite create` | team |
  | `invite redeem` | the organization |
  | `org rename`, `org archive`, `archive-status` | settings |
  | `org audit` | audit |
  | `org-key …` | API keys |

  Secrets have no console page yet (Plan 21 P21-4), so `org-secret` prints none; nor do the
  legacy tenant commands, which have no console.
- **Where it goes.** stdout stays the result. In the default mode the link is one line on
  stderr: `View in the console: <url>`. With `--output json` nothing goes to stderr; the reply
  gains a top-level `console_url` field beside `ok` and `data`.
- **Nothing on failure**: a refused or failed command prints no link.
- **`sema-app console [--org ID] [--app NAME]`** prints the page URL on stdout and opens it in
  the browser (honoring `BROWSER`, like sign-in); `--print` only prints it.
- Path segments are escaped; the link never contains a credential, key, grant or session ID.

## Consequences

- Every operation in the terminal has a place to look at it.
- A script reading the JSON reply sees one extra field; nothing in `data` changes.
