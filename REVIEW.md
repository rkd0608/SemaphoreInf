# Review instructions

SemaphoreInf is a realtime inference platform: a Go monolith (`cmd/`, `pkg/`), PostgreSQL
migrations (`infra/migrations/`), a React console (`console/`), Python infra tools (`infra/`,
`tools/`, `runner/`) and the Runtime SDK (`sdk/`, published as its own repository). It bills
customers for GPU time and model use, so mistakes in billing, isolation or secrets reach money
and customers directly.

## What Important means here

Mark a finding Important when it would do any of the following once merged:

- Put a secret into the repository, a log line, an error message or a command line.
- Add or change the root `sema-app` binary.
- Make a migration fail, or change data, when it runs a second time.
- Turn on a flag-gated feature for anyone who did not set its flag.
- Charge a customer wrongly, let usage run unbilled, or let an organization exceed its credit
  floor or spend limit.
- Let one organization read or change another organization's rows, apps, caches or sessions.

Style, naming and refactoring suggestions are Nit at most. Report at most five Nits per review.

## Always check

### Secrets

- No API keys, tokens, passwords, private keys, kubeconfigs, cloud credentials or `.env` files
  in the diff, including tests, fixtures, docs, scripts and CI files. Obvious placeholders such
  as `test-key` or `example` are fine.
- Credentials come only from the process environment or the platform's secret store at run time.
  Flag code that writes a credential to disk, logs it, puts it in an error, a URL or a process
  argument, or returns it from an API after creation.

### The root `sema-app` binary

- `sema-app` at the repository root is a locally built binary that is tracked by mistake. A PR
  must never add it or change it. Flag any diff that touches that path, and any other compiled
  binary or build output added to the tree.

### Migrations (`infra/migrations/NNNN_name.sql`)

The service applies the whole migration list on every start (`defaultAppMigrations` in
`cmd/sema-app/durable.go`), so every migration runs many times against a database that already
has it.

- Every statement must be safe to rerun: `CREATE TABLE IF NOT EXISTS`, `CREATE INDEX IF NOT
  EXISTS`, `ADD COLUMN IF NOT EXISTS`, `DROP ... IF EXISTS`, and `DO $$ ... $$` blocks that check
  the catalog before adding constraints, types or triggers. Plain `CREATE`, `ALTER ... ADD`,
  `INSERT` without `ON CONFLICT`, and unguarded `UPDATE` or `DELETE` that changes rows on each run
  are Important.
- A shipped migration's effect must not change. Editing an old file, or dropping a column that an
  earlier migration re-adds on the next start, is Important.
- A new migration number must not collide with an existing file, and the file must be added to
  `defaultAppMigrations` in order.
- Schema that the running version still reads must not be dropped or renamed in the same release
  (rolling deploys run old and new code together).

### Flag-gated features default off

- A feature merged behind a flag (an environment variable such as `SEMAFORE_SNAPSHOT_SPEC`) must
  be off when the variable is unset, empty or unrecognised. Only an explicit on value enables it.
- With the flag off, the feature must not run, and inputs that need it are refused with a clear
  error rather than silently ignored.
- Flag a PR that turns a flag on by default, in code, in infra templates, in deployment config or
  in CI, unless the PR description states that decision.
- Tests of the feature set the flag themselves.

### Billing and credit safety

- Money is integer micros (`*_micros`, `int64`). Floating point in a price, charge, balance or
  ledger amount is Important.
- Charges and settlements are idempotent: a retry, a duplicate event or a second settle of the
  same session must not charge twice. Look for a unique key or an `ON CONFLICT` guard on ledger
  writes.
- Balance changes and the reads that decide them happen in one transaction or under a row lock.
  Read-then-write races on credit accounts are Important.
- Every billable path is metered: customer GPU apps per GPU-second from replica ready to release,
  realtime sessions per their billing record. A new path that starts GPU work or a session without
  a billing record is Important.
- Refused or failed requests that never started work must not be charged.
- Credit floors, monthly spend limits, playground limits and free-credit rules are enforced on the
  new path too. Free-credit-only and strict accounts must stop at their limit.
- Test-key sessions use the test ledger only and never touch real balances.
- Prices come from reviewed catalog or pricing data, not constants inside handlers.

### Organization isolation

- Every query on customer data is scoped to the caller's organization (`org_id`). Catalog rows
  that other organizations may read must be marked as such explicitly.
- API handlers check the caller's organization and role before reading or changing an app,
  session, key or cache.

### Claims in docs and status files

- Docs, ADRs and status files must not present local, fake or simulated runs as real GPU or
  production evidence. Flag a qualification or performance claim that cites no result file.

## Do not report

- Anything CI already enforces: `go build`, `go vet`, golangci-lint, ruff, formatting and type
  errors.
- Lockfiles (`go.sum`, `uv.lock`, `package-lock.json`, `Cargo.lock`) and generated files.
- Files under `scratchpad/`, `reports/` and `.claude/worktrees/`.
- Prose style in `docs/` beyond the claims rule above.
