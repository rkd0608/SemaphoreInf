---
description: Run the project gates and report exact results
agent: verifier
subagent: true
---

Run from the repository root. Report every command, its exit code and its result. Do not fix
anything.

## Always

1. `go build ./...`
2. `go vet ./...`
3. `go test -race -count=1 ./...`
4. Go lint on new changes:

   ```sh
   LINT=${GOLANGCI:-/private/tmp/sema-r6-tools/golangci-lint}
   test -x "$LINT" || LINT="$HOME/go/bin/golangci-lint"
   "$LINT" run --new-from-rev=HEAD ./...
   "$LINT" fmt --diff
   ```
5. `ruff check .`
6. `ruff format --check .`

## When PostgreSQL and ClickHouse are up

Check with `pg_isready` and `curl -sf http://127.0.0.1:8123/ping`. If both answer, run the
durable suite with the CI variables:

```sh
SEMA_TEST_PG='postgres://semaphore:semaphore@localhost:5432/sessions?sslmode=disable' \
SEMA_TEST_CLICKHOUSE='http://127.0.0.1:8123' \
SEMA_CLICKHOUSE_USER='semaphore' \
SEMA_CLICKHOUSE_PASSWORD='semaphore' \
go test -race -count=1 ./...
```

If they are not up, say so and report the plain race suite only.

## Touched-area suites

Use `git diff --name-only HEAD` (plus untracked files) to decide.

- `infra/localstack/**`:
  - `python3 infra/localstack/stack.py check`
  - `python3 -m pytest infra/localstack/tests -q`
- `infra/validation/**`:
  - `infra/validation/.venv/bin/python -m pytest infra/validation/tests -q`
- `tools/agent_harness.py` or `.agent-harness/**`:
  - `infra/validation/.venv/bin/python -m pytest tools/tests/test_agent_harness.py -q`
- `runner/**`, `adapters/**`, `bench/**`:
  - `runner/.venv/bin/python -m pytest -c adapters/pyproject.toml adapters/tests bench/tests`
- `console/**`:
  - `(cd console && npx tsc --noEmit && npx vitest run && npm run build)`

If a command cannot run because a store, container or dependency is missing, report the exact
reason and mark it `SKIPPED`. Never mark it passed.

End with a table of command, exit code and result, then `VERIFY PASS` or `VERIFY FAIL`.
