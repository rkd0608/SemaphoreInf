# Local organization archive after drain

An owner can start archive with `POST /v1/orgs/{org}/archive` and read its progress with
`GET /v1/orgs/{org}/archive`. Apply the default migrations before starting the API. With a local
owner credential, the loopback CLI exposes the same operations.

```sh
sema-app org archive --org "$sema_local_org"
sema-app org archive-status --org "$sema_local_org"
```

The request durably suspends all organization apps, cancels staged deployments, and fences new
admission and worker claims. Connected WebSockets can finish on their pinned worker. The archive
status reports the open session, unconfirmed replica, and unresolved allocation counts.

A pending request returns HTTP 202 and a status URL. The control-plane sweeper marks the
organization archived once sessions end, workers have confirmed removal, and associated allocation
records are terminal. A lost worker epoch alone cannot settle cleanup. A drained organization can
archive in the initiating request. Retrying the same request preserves its timestamp and audit
history. Organization members retain access to records under their existing roles, and authorized
managers can still revoke service keys.

## Verification, 2026-11-12

Both focused PostgreSQL tests passed five race-enabled runs on macOS and PostgreSQL 17.11. The
working tree was based on `52f8f0b36189`.

- The rollout test started archive through the HTTP API while a WebSocket was live. A new
  WebSocket and an app resume were refused, and the original connection still echoed bytes.
  After it closed, the API sweeper completed the archive, the CPU worker listeners stopped,
  and the usage report retained all five sessions from the test. A retry returned the same archive.
- The directory test verified that a lost replica and simulated `unknown` and `terminating`
  allocation records held the archive in `cleanup_pending`. Host reap confirmation and terminal
  allocation state allowed it to finish. It also checked staged deployment cancellation, grant
  minting and invite redemption refusal, and one audit event for each archive transition.
- The loopback CLI test verified the archive request and status routes. The full Go race suite
  and `go vet` passed. PostgreSQL shutdown was confirmed.

Hosted provider teardown and provider-backed allocation reconciliation remain separate gates.
[Rollout test](../../pkg/appapi/local_rollout_test.go) · [Directory cleanup test](../../pkg/directory/appdir/organization_archive_test.go)
