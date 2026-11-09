# ADR-058: App registry, tenant keys and the deploy API

- **Status:** Accepted 2026-11-08. This is plan 12 task S3, approved by the user: "Yes, start S3".
- **Builds on:** ADR-057 (the durable directory) and ADR-056 (the black-box contract).

## Decision

1. **Registry:**
   - A customer deploys an app spec through an HTTP API. The `app_registry` table stores the
     spec, its digest, a version and an owner tenant.
   - App names are globally unique, because they form the session URL.
   - Redeploying the same digest changes nothing. A new digest increments the version.
   - Delete marks the app deleted. Agents then retire its replicas once they are idle, and
     gateways refuse new sessions for it.
2. **Tenant keys:**
   - An operator, holding an admin token from the environment, creates a tenant and receives
     its key. The key is shown once; only its SHA-256 is stored.
   - The key authenticates the deploy API and, as a bearer token, session connections to the
     tenant's own apps. A key never reaches another tenant's app.
   - Revocation is a timestamp.
3. **Placement (minimal, not scaling):**
   - Each agent declares slots, each with a fixed host port and an operator-assigned GPU set.
   - A free slot claims a replica for an active app whose GPU request matches the slot exactly,
     when that app has fewer live replicas at its current digest than it wants.
     - "Wants" is `max(min_warm, 1)` in S3. Demand-driven scaling is S4.
     - The claim locks the registry row, so two agents cannot over-provision one app.
   - Replicas whose digest is stale, or whose app was deleted, are retired once empty: never
     with sessions held.
4. **Gateways serve every registered app.**
   - A gateway reads the app's current digest and session limits from the registry when it
     admits a session.
   - It authenticates by key lookup, cached briefly.
5. **Logs:** agents push a bounded tail of each replica's container output into the directory.
   The API serves it, so customers never need host access.
6. **Private images:** private registry pulls are covered in the
   [Private registry pulls](#private-registry-pulls) section below.

All database access stays in `pkg/directory/appdir` (ADR-001). The HTTP API is a separate package
that only calls the store.

## Consequences

- The S2 fixed-spec agent and gateway modes are replaced by registry-driven ones. The S2 crash
  proof is rerun against them.
- Still out of scope: billing integration, a web dashboard, SSO and certifications.

## Private registry pulls

- A deploy may include registry credentials: server, username and token.
- **Storage:** the API encrypts them with AES-256-GCM, using an operator key held in
  `SEMA_APP_SECRET_KEY` (environment only). Only the ciphertext is stored. Credentials are never
  returned by the API and never logged.
- **Use:** before creating a replica, an agent with the same key decrypts the credentials and
  writes them to a fresh `0700` Docker config directory. It runs one `docker --config <dir> pull`
  of the digest-pinned image, then deletes the directory. The credentials never touch the host's
  default Docker config.
- **Deploying without credentials:** public images, or images the operator has already made
  pullable.
- **Not covered yet:** rotating the operator key, and integrations with external secret
  managers. These are later product work.
