# Local web console verification

2026-11-15. The console ran through the loopback Vite proxy against the compiled
`sema-app` organization API, PostgreSQL 17, the durable gateway, and a Docker
echo worker. The disposable fixture contained two organizations, an owner and a
viewer in the first organization, an owner in the second, and seven settled echo
sessions in the first organization.

| Check | Observed result |
| --- | --- |
| Owner in the browser | Overview showed one ready replica and seven settled sessions. The echo app showed its session endpoint and active revision. Usage listed the seven settled sessions. Logs displayed the snapshot explanation and the empty state. |
| Second organization in the browser | A separate proxy using the second owner's credential showed zero apps and no settled sessions. Following the first organization's echo logs URL returned the browser to the second organization's overview. |
| Console API client | All 19 live cases in `console/dev/live-contract.test.ts` passed. They covered the owner read routes, preset UTC usage windows, the CSV header, viewer read and write restrictions, and refusal of a second organization's direct attempts to reach the first organization's app, logs, usage, and other routes. |
| Local checks and cleanup | TypeScript, the production build, and all 79 offline unit tests passed. Both Vite listeners, the API, the gateway, the agent, and PostgreSQL stopped. The disposable Docker container and database were removed. |

To rerun the client check, provision a disposable local API with a seeded app and
set `SEMA_LIVE_API_URL`, `SEMA_LIVE_ORG`, `SEMA_LIVE_APP`, `SEMA_LIVE_TOKEN`,
`SEMA_LIVE_VIEWER_TOKEN`, and `SEMA_LIVE_OUTSIDER_TOKEN` in the test process.
From `console/`, run `npm test -- dev/live-contract.test.ts`. The test skips the
viewer and second-organization cases if their respective credentials are absent.

This closes the local read-only console slice. The browser run exercised the
logs empty state and settled usage reads. It did not exercise populated output,
the browser CSV download, or mutation flows against the live fixture. Hosted
same-origin routing, security headers, and OIDC sign-in remain part of
[CONSOLE-02](../plan/18-platform-blueprint.md#live-logs-and-the-web-console).
