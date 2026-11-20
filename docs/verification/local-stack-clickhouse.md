# Local stack with ClickHouse, 2026-11-20

Plan 22 piece **P22-A2** ([plan](../plan/22-mvp-backend-and-providers.md)). The Plan 20 local
stack ([`infra/localstack`](../../infra/localstack)) now includes ClickHouse, so the API and
controller start with `--clickhouse-url` exactly as staging will. Everything is local Docker and
loopback; no cloud, GPU, credential or network dependency.

## What changed

- `compose.yml` adds a per-run `clickhouse/clickhouse-server:24.8-alpine` service with a
  generated password, the `sema` database, a `/ping` health check, and a loopback HTTP port.
- `stack.py` generates the ClickHouse password, exports it to Compose, starts ClickHouse with
  the PostgreSQL/registry group, and passes `--clickhouse-url http://127.0.0.1:8124
  --clickhouse-database sema` plus `SEMA_CLICKHOUSE_USER/PASSWORD` to both the API and the
  controller. The outbox shipper and the console series read are therefore exercised by every
  stack run, and teardown removes the container with the run's project.
- No ports collide with the developer stack (ClickHouse is on 8124, not 8123).

## Evidence

```
python3 infra/localstack/stack.py check
[..] starting PostgreSQL, ClickHouse and the registry
[..] stack ready: API https://api.sema.localhost:8443  Grafana http://127.0.0.1:3000
[..] check passed: edge HTTP 400, scrape targets ['api','containers','controller','gateway-a','gateway-b','turn']
[..] teardown verified: nothing left
EXIT=0
```

The same check passed before the ClickHouse addition, so the comparison isolates the new
service: the stack still reaches ready, the API and controller accept the ClickHouse flags, and
teardown leaves nothing. The console's series read is covered separately by the API and
ClickHouse tests; this proof is that the real processes boot with the real wiring.

## Limits

- `check` does not sign in (it uses a placeholder OIDC secret by design), so it does not read an
  authenticated chart through the edge. A `run` needs the Auth0 test user and the user's
  network; that remains a local `run` item, not a code gap.
- This is a local stack, not staging: one ClickHouse server, no backup, no retention policy.
  ADR-101's staging choice (managed or one machine) is still open at STAGE-01.
- The ClickHouse password lives only in the run's process environment and Compose's container
  environment, never in a file or report.
