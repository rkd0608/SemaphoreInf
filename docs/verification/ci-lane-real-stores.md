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
  - The job sets `SEMA_TEST_DOCKER=1`, so the real container lifecycle and recycle tests run
    instead of skipping. The compiled-load fixture stays opt-in until its burst expectation is
    stabilized under capacity retries (ADR-090).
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

## Limits

- Lint and format are clean repo-wide under the CI versions now: `golangci-lint` 65 findings → 0
  (checked errors at each call site, three lowercase error strings, three De Morgan rewrites,
  scoped exception for three test fixtures), `ruff` 0.17.3 117 → 0 (raw pytest match patterns,
  unused-unpacking prefixes, scoped fixture/docstring/line-length exceptions), and
  `ruff format --check` passes. The zsh-only onboarding prompt test now skips on a host without
  zsh; that was the `wave2-integration` failure.
- The remote lane passes `go-lint`, `python-ruff`, `wave2-integration`, `console` and
  `protobuf-lint`. The one red job is the **coverage gate**, a long-standing shortfall:
  `agent` 67.4%, `appapi` 60.8%, `appartifact` 32.4%, `appauth` 0%, several provider packages
  0–74%, against the plan 08 floors (75%; 85% for directory/placement/metering). That is a
  coverage program or an explicit policy decision, not a lane defect; it was red before this
  piece.
- The compiled-load fixture stays opt-in: its two-session burst asserts one refusal, but the
  client retries a refusal by design (ADR-090), so the outcome depends on queue timing.
- MinIO-backed artifact tests remain opt-in (`SEMA_TEST_MINIO`), as ADR-111 records.
- CI covers Linux only; the macOS-specific evidence (Keychain, local Docker) stays in the dated
  local reports.
- A green lane is not hosted or GPU evidence, and it does not renew any run authorization.
