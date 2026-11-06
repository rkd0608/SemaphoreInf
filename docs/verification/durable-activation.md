# Durable activation foundation - local evidence

Verified **2026-11-04**, disposable local PostgreSQL 17, no GPU/cloud allocation. This is the first
implementation unit of the integrated serving flow, not production serving qualification.

## Implemented contract

[ADR-017](../adr/0017-durable-session-activation.md),
[implementation](../../pkg/directory/activation.go),
[real transaction tests](../../pkg/directory/activation_test.go),
[migration](../../infra/migrations/0002_activation.sql).

- `SeedFleet`: provision an empty fleet once; cannot reset occupied inventory.
- `Fleet`: read a detached revisioned snapshot.
- `Activate`: lock fleet, verify identical retries or expected revision, run conservative placement,
  provision session, reserve capacity, create epoch 1 and persist RESERVED launch intent/audit atomically.
- `PendingActivations`: recover request metadata and original ownership receipt after a process restart.
- `MarkActive`: acknowledge readiness only for matching tenant, runner, epoch and live lease.
- `Release`: require trusted execution-stop confirmation; atomically close/fence and release capacity.
  Release is idempotent. Expiry alone never releases capacity. Shared-container budget remains charged
  exactly once when the founding session leaves, and is returned only when the final session releases.
- Legacy `TryBump` rejects activation-managed sessions so callers cannot move ownership independently
  of reservations. Closed-session heartbeats cannot resurrect the lease.

All public methods here are **internal trusted authority primitives**. They do not authenticate an HTTP
client, prove a provider stopped execution, validate registry provenance, start a runner or schedule a GPU.
Callers must verify the current lease before launching/adopting execution; an idempotent receipt does not
renew its original lease. A commit error is an uncertain outcome resolved by identical retry.

## Evidence

Passing real-Postgres cases cover:

1. Sixteen competing sessions against the same fleet revision: one capacity/epoch winner.
2. Sixteen identical concurrent creates: every retry discovers the same single reservation.
3. Reopen the authority client and rediscover durable request/receipt after a lost response.
4. Changed-tenant create conflicts; wrong runner/epoch, expired readiness and stale releases fail.
5. Unmeasured profiles, stale fleet revisions and occupied dedicated GPUs reject without partial writes.
6. A deliberately failing final audit insert rolls back session, ownership and capacity together.
7. A deliberately failing release audit insert rolls back closure, expiry and capacity return together.
8. Founding-session shared-container release transfers the charge; final release returns the budget.
9. Cancelled operations fail, seed cannot reset capacity, expiry preserves reservation, closed identities
   cannot be recreated and legacy epoch changes cannot bypass managed activation.

Verification completed:

- `go test -race ./...` with real disposable Postgres and required Python process integration: pass.
- First-party race/coverage suite plus `tools/check_go_coverage.py`: pass. Directory **85.8%**, admission
  **100%**, placement **97.6%**, gateway **77.3%**, agent **78.9%**. Required floors preserved.
- `golangci-lint run`, `golangci-lint fmt --diff`, `git diff --check`: pass.

An initial attempt to collect coverage on every package hit the local Go toolchain's missing `covdata`
tool for entrypoint/generated packages. The full race suite passed without that instrumentation; the
required first-party coverage suite (excluding generated bindings/entrypoint stubs, as CI does) passed.
No remote CI or production-deployment result is claimed. Disposable database stopped after verification.

## Reproduce

Use an isolated/disposable database: the existing directory test helper truncates its test tables.
Apply no migrations manually; the integration helper applies migrations 0001 and 0002.

```sh
SEMA_TEST_PG='postgres://USER:PASSWORD@127.0.0.1:PORT/DATABASE?sslmode=disable' make test-activation
```

The target rejects a missing DSN so these transaction tests cannot silently skip. Default cloud-free
unit runs still skip Postgres cases when SEMA_TEST_PG is unset, matching existing repository behavior.

## Next integration boundary

Wire authenticated tenant policy and trusted profiles into a create-session service, then an agent
launcher that reads durable intents, rechecks authority, starts/adopts a runner and acknowledges ready.
Runner stop confirmation must precede release; lease expiry is not confirmation. Add bounded retry and
reconciliation without duplicating execution. Profile registry/freshness, host health updates, tenant
quotas, managed takeover, production gateway/storage and usage accounting remain unfinished.

The singleton fleet lock is a deliberate correctness-first serialization point, not a throughput claim.
No qualified real-engine profile was registered. The [engine-state assessment](engine-state-feasibility.md)
keeps pause/checkpoint/packing disabled until their contracts and GPU evidence exist.
