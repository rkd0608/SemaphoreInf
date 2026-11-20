# ADR-111 One CI lane for the real stores, Docker and the console

Status: accepted 2026-11-20 for P22-C2.

## Context

The Go suite's durable tests need PostgreSQL; the console's time-series tests need ClickHouse;
the container tests need Docker; and the console has its own type, test and build toolchain. The
existing CI ran PostgreSQL but not ClickHouse, never ran the container tests (they skip without
`SEMA_TEST_DOCKER`), had no console job, and nothing checked that a new migration reached the
durable start-up list. That is how "works locally" and "green in CI" drift apart.

## Decision

1. **Services, not mocks, for the two stores the suite already uses.** The Go job runs
   `postgres:16-alpine` and `clickhouse/clickhouse-server:24-alpine` as service containers with
   health checks, and exports the same variables local verification uses
   (`SEMA_TEST_PG`, `SEMA_TEST_CLICKHOUSE`, `SEMA_CLICKHOUSE_USER`, `SEMA_CLICKHOUSE_PASSWORD`).
   A test that needs a store now fails when the store is absent rather than silently skipping in
   CI; local runs without the variables still skip.

2. **Docker tests run on the runner.** The job sets `SEMA_TEST_DOCKER=1`, so the real container
   lifecycle, recycle and scratch tests execute. The runner's Docker is the same engine the tests
   assume; no privileged mode, host mounts or GPU are requested. The compiled `sema-app` load
   fixture (`SEMA_TEST_APP_BINARY`) stays opt-in: its two-session burst asserts one capacity
   refusal, but the load client retries a refusal by design (ADR-090), so the outcome depends on
   how fast the queue clears. That test is a separate hygiene item, not a gate for the lane.

3. **The console is a first-class job.** Node 22 with `npm ci`, then `tsc --noEmit`,
   `vitest run` and the production bundle, using `console/package-lock.json` for a reproducible
   install. The console's schemas and demo transport are the contract with the API, so they are
   gated exactly like Go code.

4. **The migration list is tested, not reviewed by eye.** A Go test compares
   `defaultAppMigrations` with every `.sql` under `infra/migrations` (except the three
   pre-directory engine migrations applied by the sessions package) and requires the same order.
   A new migration that is not listed now fails locally and in CI.

5. **Pins stay explicit.** golangci-lint stays at the version the Makefile already pins
   (v2.15), ruff at 0.17.3, the Go toolchain at the module's version, Node at 22. No workflow
   installs an unpinned linter or a moving "latest" tag.

## Consequences

- A ClickHouse, Docker or console regression fails the same run that changes it, not a later
  staging attempt.
- CI needs network access to pull two service images and the public base images the container
  tests use; the runner already has it. The user's paused network affects live/staging runs, not
  this lane.
- No cloud credential, GPU or paid resource is involved. A green lane is not evidence of a
  hosted run; it is evidence that the local proof still reproduces on a clean machine.
- MinIO-backed artifact tests stay opt-in (`SEMA_TEST_MINIO`): they demand a disposable bucket
  and create one per run, which is a deliberate operator choice rather than a default service.
