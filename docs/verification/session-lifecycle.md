# Authenticated lifecycle service and agent integration

Verified 2026-11-04. Local Postgres 17, HTTP boundary, agent controller and simulated execution; no GPU.
See [ADR-018](../adr/0018-authenticated-local-session-lifecycle.md).

## Delivered

- `pkg/sessions`: authenticated POST /v1/sessions, GET and DELETE /v1/sessions/{id}; strict bounded
  request bodies, operator-owned model policy, tenant isolation and non-leaking error responses.
- `pkg/directory`: tenant-scoped lifecycle reads, durable DRAINING close intent, agent reconciliation feed.
- `pkg/agent`: start/adopt/ready/heartbeat/stop/release controller and a local process adapter with
  agent-lifetime execution, explicit readiness probe and fail-closed absence handling.
- `cmd/sema-cp`: runnable loopback-only development service with explicit simulated execution and
  periodic bounded reconciliation. It uses real Postgres reservations/epochs, not an in-memory authority.

`ACTIVE` means last acknowledged readiness. The executable's readiness is explicitly simulated;
no realtime inference/media endpoint is wired by this change. Real execution failure reporting and
external-agent process adoption remain unfinished.

## Verification

- Full `go test -race ./...` passes, including real Postgres serving lifecycle and existing Python gateway
  integration. New end-to-end tests exercise eight duplicate creates -> one simulated start, tenant
  isolation, controller recreation/adoption, failed stop retaining capacity, persisted close completion,
  closed identity rejection, independent same client ID across tenants and lease-expiry cleanup.
- Agent unit tests exercise readiness/authority failures, close during start, expiry without restart,
  missing active execution, unknown stop confirmation and actual local child-process lifetime/teardown.
  The child is a sleep process used to test ownership of process lifetime, not a model readiness proof.
- HTTP tests reject client-supplied tenant/owner fields, unapproved models, malformed/oversized requests,
  wrong credentials and foreign inventory. Pending launch and close remain 202; private errors are hidden.
- Required first-party coverage floors pass: directory 85.2%, agent 84.9%, sessions 96.3%, admission 100%,
  placement 97.6%, gateway 77.3%. Lint and formatter checks pass.
- Built executable smoke on real loopback HTTP/Postgres passed authentication, create/retry, close and
  graceful shutdown. A second active fake session was durably closed/released on shutdown. An ephemeral
  generated credential was held only in process environment and never saved/logged.

Disposable local service and database were stopped after validation. No deployment or cloud test ran.

## Local use

Use a disposable database; `--init-db` applies the repository's simple development DDL. It is not a
production migration tool. Database connection and tenant token come from environment, not arguments.
Choose a random API token of at least 32 characters. Do not commit it.

```sh
export SEMA_DEV_PG='postgres://USER:PASSWORD@127.0.0.1:PORT/DATABASE?sslmode=disable'
# Set SEMA_DEV_API_TOKEN to a random local-only credential (32+ characters).
go run ./cmd/sema-cp --dev-fake --init-db
```

Run from the repository root. Address defaults to 127.0.0.1:8090. The only configured tenant is local-dev,
agent local-fake-agent, host local-fake-host and model alias fake. Test memory quantities are deliberately
synthetic and never registered as a real-engine profile. Existing incompatible inventory fails closed.

```sh
curl -H "Authorization: Bearer $SEMA_DEV_API_TOKEN" -H 'Content-Type: application/json' \
  -d '{"id":"demo","model":"fake"}' http://127.0.0.1:8090/v1/sessions
curl -H "Authorization: Bearer $SEMA_DEV_API_TOKEN" http://127.0.0.1:8090/v1/sessions/demo
curl -X DELETE -H "Authorization: Bearer $SEMA_DEV_API_TOKEN" http://127.0.0.1:8090/v1/sessions/demo
```

An ACTIVE fake session is safe to retry; changing model policy for an existing identity conflicts rather
than mutating it. DRAINING means stop/release still needs completion. Controller errors do not authorize
freeing capacity. Reconciliation never silently recreates missing ACTIVE execution with fresh model state.

## Next boundary

Wire the controller to a recoverable real-runner registry and generated authenticated agent RPC, then the
Python runner's ready/lease handshake and existing gateway stream. Preserve the distinction between
resident reconnect and full model-state recovery; current engine pause/checkpoint limits still apply.
