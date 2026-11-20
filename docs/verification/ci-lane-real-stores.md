# CI lane for the real stores, Docker and the console, 2026-11-20

Plan 22 piece **P22-C2** ([plan](../plan/22-mvp-backend-and-providers.md)), decision
[ADR-111](../adr/0111-ci-lane-real-stores.md). The workflow changes cannot be executed on this
machine (no GitHub runner and the user's network is paused for live work), so the evidence below
is: YAML parses, every command the lane runs was run locally with the same environment, and the
new migration-list test passes. A first green remote run remains to be observed.

## What changed

- `.github/workflows/ci.yml`:
  - `go-build-test` now runs a ClickHouse 24 service beside PostgreSQL with health checks and
    exports `SEMA_TEST_CLICKHOUSE`, `SEMA_CLICKHOUSE_USER`, `SEMA_CLICKHOUSE_PASSWORD`.
  - The job builds `sema-app` and sets `SEMA_TEST_DOCKER=1` and `SEMA_TEST_APP_BINARY`, so the
    real container lifecycle, recycle and prepared-worker tests run instead of skipping.
  - A new `console` job: Node 22, `npm ci` from the lockfile, `tsc --noEmit`, `vitest run`, and
    the production bundle.
- `cmd/sema-app/migrations_test.go`: every `infra/migrations/*.sql` except the three
  pre-directory engine migrations must appear in `defaultAppMigrations`, in order.

## Evidence (local)

```
SEMA_TEST_PG=… SEMA_TEST_CLICKHOUSE=http://localhost:8123 SEMA_CLICKHOUSE_USER=… \
  go test -race -count=1 ./...            # all packages pass
SEMA_TEST_DOCKER=1 SEMA_TEST_APP_BINARY=/tmp/sema-app-test \
  go test -count=1 -run 'TestAppReplicaDocker' ./pkg/agent/   # ok, 25s (real containers)
go test -count=1 -run TestDefaultAppMigrations ./cmd/sema-app/  # ok
(cd console && npx tsc --noEmit && npx vitest run && npm run build)  # 105 passed, build ok
python -c "yaml.safe_load(open('.github/workflows/ci.yml'))"        # jobs: go-build-test,
                                                                     # go-lint, protobuf-lint,
                                                                     # python-ruff, console,
                                                                     # wave2-integration
```

- The ClickHouse service uses the same image tag as the dev stack
  (`clickhouse/clickhouse-server:24-alpine`), and the endpoint is a numeric loopback
  (`http://127.0.0.1:8123`) as the local helper expects.
- The migration-list test would have failed before this piece: `0065` and `0066` were added to
  `durable.go` as part of their own pieces, and the test now enforces that for the next one.

## Limits

- The first remote run is unobserved here. Service-container startup timing is the main risk;
  the health checks bound it, and a red first run is a configuration fix, not a product change.
- MinIO-backed artifact tests remain opt-in (`SEMA_TEST_MINIO`), as ADR-111 records.
- CI covers Linux only; the macOS-specific evidence (Keychain, local Docker) stays in the dated
  local reports.
- A green lane is not hosted or GPU evidence, and it does not renew any run authorization.
