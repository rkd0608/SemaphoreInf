# Semaphore console

The web control desk for an organization on Semaphore: apps, deployments, logs, diagnostics,
usage, team, API keys and the audit log. It is a static React app and a client of the
organization API (`/v1/orgs/...`). Features, metric definitions and the backend contract are in
[plan 19](../docs/plan/19-web-console.md).

## Run it

```sh
npm install
npm run demo      # fixture data in the browser, no backend needed
```

Against a local API (the organization API from `sema-app`, bound to loopback):

```sh
SEMA_API_URL=http://127.0.0.1:8080 SEMA_CONSOLE_TOKEN=<organization credential> npm run dev
```

The credential stays in the dev server's process. It is added to proxied `/v1` requests and is
never sent to the browser. The dev server binds to `127.0.0.1` and refuses `/v1` requests that
come from any other web page ([`dev/proxyGuard.ts`](dev/proxyGuard.ts)).

Hosted, the built files (`npm run build` → `dist/`) must be served from the same origin as the
API. The browser then uses the API's `HttpOnly` session cookie, and the API's `Origin` check
covers writes. The console never stores a credential in browser storage or in a URL.

## Check it

```sh
npm run typecheck
npm test            # unit tests
npm run coverage
npm run build
```

## Layout

| Path | What is there |
| --- | --- |
| `src/api/schemas.ts` | Every response shape, validated before the UI uses it |
| `src/api/client.ts` | Envelope, error mapping, request IDs |
| `src/api/hooks.ts` | One hook per API read or write; refresh intervals |
| `src/api/usage.ts` | Usage window fetch, with splitting when a window is too large |
| `src/api/mock/` | Demo fixtures and an in-browser stand-in for the API |
| `src/lib/metrics.ts` | Metric definitions (slot use, percentiles, peak concurrency, buckets) |
| `src/lib/permissions.ts` | Which controls each role sees. The API enforces the real rules |
| `src/components/` | Shell, charts and shared UI |
| `src/pages/` | One file per screen |
| `src/styles/tokens.css` | Colours, type and spacing for the dark and light themes |

## Not built yet

Deploying from the browser, secrets, a live log tail, tenant-visible limits and latency metrics
need backend work first. Plan 19, section 4 lists it. The live local API, PostgreSQL, Docker
echo worker, and second-organization isolation were verified on 2026-11-15.
[Verification](../docs/verification/local-web-console.md)
