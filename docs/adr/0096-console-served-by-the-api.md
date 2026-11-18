# ADR-096 — The API serves the web console from its own binary

Accepted, 2026-11-18 (user direction, staging fix plan item 5). Related:
[Plan 19](../plan/19-web-console.md), [Plan 20](../plan/20-local-end-to-end.md).

## Context

Locally, Caddy served `console/dist` on the API's origin with a strict policy. Staging has no
Caddy: the load balancer forwards everything that is not a session path to the API, so `/`
returned 404 in the second staging suite run. A production deploy would have had no console.

## Decision

- `sema-app api` serves the console on the API origin. Every path outside `/v1/` goes to the
  console; `/v1/` stays the API's. No new host, bucket or CDN.
- The bundle is embedded with `go:embed` in package `console`, behind the `console` build tag,
  because `console/dist` is a build output that is not committed. The staging release pack and
  the local stack run `npm run build`, then build `sema-app` with `-tags console`. A binary
  built without the tag serves no console (404) and says so at startup.
- Serving rules:
  - GET and HEAD only.
  - An existing file is served with its type. Hashed files under `/assets/` are cached for a
    year as immutable; everything else, including `index.html`, must revalidate.
  - A path without a file extension that names no file gets `index.html` (client-side routes).
    A missing file with an extension is 404, so a stale asset never comes back as HTML.
  - Every console response carries the headers Caddy set: the same Content-Security-Policy,
    `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer` and
    `X-Frame-Options: DENY`.
- The local stack takes the same path: Caddy forwards all non-session paths to the API and no
  longer mounts `console/dist`.

## Consequences

- Staging and production serve the console exactly as locally, from the binary that serves the
  API, so the two cannot drift apart.
- A console change needs a new `sema-app` build. That is already how the API ships.
- The policy is defined once, in Go.
