# S3 evidence: customer deploy surface (2026-11-08)

- **Task:** plan 12 S3. **Design:** [ADR-058](../adr/0058-app-registry-and-deploy-api.md).
- **Spend:** CPU implementation plus two separately approved Moshi GPU attempts; cumulative reserved compute $212.809999 (not billed spend).
- **Result:** built and passing locally; [Moshi attempt 2](s3-moshi-result-20261108b.md) passes the
  second-stack GPU/duplex technical proof. **S3 remains open** for an outside person onboarding
  unaided; the agent-run GPU harness does not satisfy that independent proof.

## What was built

- **Registry, tenants and keys:** [0005_app_registry.sql](../../infra/migrations/0005_app_registry.sql)
  and `pkg/directory/appdir/registry.go`.
  - Keys are stored only as SHA-256.
  - App names are global, and an app has exactly one owning tenant.
  - Redeploying the same digest does nothing; a new digest becomes a new version.
  - Delete stops admissions at once.
- **Placement:** `ClaimReplica`. A free agent slot claims a replica for an active app whose GPU
  request matches the slot exactly, up to `max(min_warm, 1)`. The registry row lock prevents
  over-provisioning. Stale or deleted replicas are retired once empty, never with a session held.
- **Agents are registry-driven** (`--slots N`, or `--slot-gpus "0,1;2,3" --gpu-type H100`). They
  pull private images with sealed credentials and ship bounded log tails.
- **Gateways serve every registered app.** They authenticate tenant keys from the directory,
  cached for 5 s, and treat another tenant's app as nonexistent.
- **Deploy API** (`pkg/appapi`, `sema-app api`):
  - `POST /v1/tenants` (operator), `PUT/GET/DELETE /v1/apps/{app}`, `GET /v1/apps`,
    `GET /v1/apps/{app}/logs` and `GET /v1/usage`;
  - a consistent `{ok, data, error}` envelope;
  - server errors are logged, not leaked.
- **Private registries:** `pkg/appsecret` seals credentials with AES-256-GCM under an operator
  key held only in the environment. `agent.PullWithAuth` uses a fresh `0700` config directory
  and removes it afterwards.
- **CLI:** `sema-app app deploy|list|status|logs|delete|usage` and `sema-app tenant create`.
  Credentials come only from the environment.
- **Docs:** the [quickstart](../quickstart.md).

## Proof so far

- **API unit tests** (fake store):
  - the admin token is required to create tenants;
  - spec validation and the name match are enforced;
  - another tenant gets 404 on read, logs and delete, and 409 trying to take the name;
  - credentials are refused without an operator key, sealed with one, and never returned.
- **Seal/open tests:** a wrong key and tampered ciphertext are refused.
- **Pull test:** with a fake runtime, credentials go only to a private `0700` config, which is
  removed afterwards.
- **Process test** (`pkg/directory/appdir/chaos_test.go`, about 100 s, under `-race`). It runs
  the full customer flow on real processes, real Docker and real Postgres:
  `sema-app api`, then `tenant create`, then `app deploy`. Two agents then claim replicas
  from the registry with no spec flag. All **8 S2 crash scenarios still pass** in this mode,
  plus:

| S3 scenario | Result |
|---|---|
| Logs, status, usage via CLI | Log tails shipped; status shows `ready: 2`; usage lists the app |
| Rival tenant | Cannot read the app; its key and an unknown key cannot open sessions |
| Redeploy with a changed spec | Version 2. Both replicas rolled to the new digest; old ones retired only when empty; a session served on the new version |
| Delete | A new session is refused at once. Every replica retired and every container removed |

- The full Go race suite and vet pass. golangci-lint is clean on all S3 files.

## Still to prove (S3 is not done until these pass)

1. **Outsider onboarding:** someone who did not build this follows the quickstart and deploys
   echo and a GPU model unaided, per plan 12. We record every point where they get stuck.
   The user volunteered to test; the [CPU tester pack](s3-outsider-onboarding.md) is ready.
   Its CPU result cannot satisfy the independent GPU requirement. Both GPU attempts are consumed;
   any further GPU onboarding needs an explicit scope decision, not an automatic third run.

The folded-in S1 technical check is now **PASS**: [Moshi attempt 2](s3-moshi-result-20261108b.md),
with two full-duplex sessions, automatic restarts/baseline guards, two usage records and cleanup.
This does not replace the outsider requirement to follow the quickstart without help.

## Limits

- **Single machine:** the same limit as S2.
- **Scaling:** fixed `min_warm`; queue-driven scaling is S4.
- **No TLS:** processes listen in plain HTTP. TLS is terminated by an operator front end, which
  is not built here.
- **Operator key rotation is not implemented.**
