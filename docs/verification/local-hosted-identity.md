# Hosted OIDC browser sign-in

## Configuration

Register a confidential web client with one configured OpenID Connect provider. The discovery
document must advertise PKCE `S256`. The provider must include `email` and boolean
`email_verified` claims in the signed ID token. Register the exact redirect URI
`<public HTTPS origin>/v1/auth/callback`.

Set the following in the API process environment.

| Variable | Value |
| --- | --- |
| `SEMA_APP_DSN` | Directory database connection string |
| `SEMA_APP_ADMIN_TOKEN` | Existing operator credential |
| `SEMA_APP_ORG_SECRET_KEY` | Separate 32-byte hex key for the existing organization secret store |
| `SEMA_OIDC_ISSUER` | Exact HTTPS issuer URL from provider discovery |
| `SEMA_OIDC_CLIENT_ID` | Registered OIDC web client ID |
| `SEMA_OIDC_CLIENT_SECRET` | Registered web client secret |
| `SEMA_PUBLIC_ORIGIN` | Exact browser origin in the form `https://api.example.test` |
| `SEMA_OIDC_PILOT_SUBJECTS` | Optional JSON array of provider subjects allowed to create organizations. The default allows none. |

Apply the default migrations and run the API on loopback behind the same host's HTTPS proxy.
Preserve the browser's `Origin` header and omit callback query strings from proxy access logs.

```sh
sema-app migrate
sema-app api --listen 127.0.0.1:8080 --hosted-organizations
```

Navigate to `GET /v1/auth/login` at the public origin. The callback redirects to
`GET /v1/auth/session`, which returns the internal subject and verified email. Use the same-origin
browser session for organization calls. `POST /v1/auth/logout` revokes that session in PostgreSQL.
Organization automation continues to use scoped bearer service keys. The local dummy identity
endpoint is available only in the separate loopback local organization mode.

PostgreSQL consumes each five-minute login attempt once after matching the initiating browser,
client, issuer, and origin. The callback verifies the ID token's signature, exact issuer and
audience, nonce, expiry and verified email. Membership uses an internal identity keyed by the
provider's issuer and subject, including across email changes. Browser sessions expire after
30 minutes. Cookie-authenticated mutations require the configured `Origin`. Only allowlisted
subjects can create an organization. Other verified users can redeem invitations addressed to them.
[OpenID Connect Core](https://openid.net/specs/openid-connect-core-1_0.html) · [OAuth security guidance](https://www.rfc-editor.org/rfc/rfc9700.html)

## Verification, 2026-11-12

`TestPgHostedOIDCOrganizationSignIn` passed five times with the race detector on macOS,
PostgreSQL 17.11, and a local HTTPS provider that served discovery and JWKS, checked the PKCE
verifier, and signed ID tokens. The working tree was based on `52f8f0b36189`.

- A wrong browser, duplicate state, expired state, and callback replay were refused. A valid
  authorization code paired with a different login's state failed the provider's PKCE check.
- Wrong nonce, unverified email, wrong or additional audience, wrong issuer, expired token, and
  invalid signature produced no session cookie.
- A pilot created an organization and became its first owner. A non-pilot with the same verified
  email received a distinct identity and could join by invitation but could not create an
  organization. Transfer accepted the hosted member's internal subject.
- An email change preserved the member's internal subject. A local identity with the same email
  kept its existing session and permissions on the local path.
- The hosted API rejected the local operator bootstrap and human bearer credentials. Cross-origin
  browser writes and logout were refused. Same-origin logout invalidated the cookie server-side.

The full Go race suite, `go vet`, and `go mod verify` passed. PostgreSQL shutdown was confirmed.
Managed-provider and public HTTPS ingress verification remain open.
[Integration test](../../pkg/appapi/hosted_identity_test.go)

## CLI browser sign-in, 2026-11-12

Apply the default migrations, including `0026_app_cli_auth.sql`, before updating the hosted API.
The CLI uses the same provider registration and HTTPS callback as the browser. On macOS it uses
Keychain. On Linux install `secret-tool` from libsecret and use a desktop session with an unlocked
Secret Service keyring. The hosted origin identifies the credential entry.

```sh
export SEMA_API_URL=https://api.example.test
sema-app auth login
sema-app whoami
sema-app org list
ORG_ID=org_your_id
sema-app app list --org "$ORG_ID"
sema-app auth logout
```

`auth login`, `auth logout`, and `whoami` also accept `--origin`. Use the organization ID from
`org list` in commands that act on a specific organization. Automation can supply an authorized
scoped service key through `SEMA_API_KEY` instead of using a browser session. To use the saved
human session for organization commands, unset `SEMA_API_KEY`. The local identity issuer remains
on the loopback development path.

The CLI opens the system browser and listens temporarily on a random port at `127.0.0.1`. A
second S256 challenge binds the platform's 60-second, single-use code to the CLI. Only that code
and the CLI state travel through the loopback redirect. PostgreSQL consumes the code and creates
the 30-minute session in one transaction. The CLI receives the credential over HTTPS and stores
it in the OS credential store. Authenticated requests refuse redirects. Logout revokes the
server session before removing the local entry. Omit authentication query strings and exchange
bodies from ingress access logs.
[OAuth for native apps](https://www.rfc-editor.org/rfc/rfc8252.html) · [PKCE](https://www.rfc-editor.org/rfc/rfc7636.html)

At base `52f8f0b36189` with working-tree changes, the CLI tests exercised a real local callback
listener and HTTPS exchange fixture. They verified wrong host and state refusal, duplicate
callbacks, per-origin storage, failed-save revocation, retryable logout, and redirect refusal.
PostgreSQL 17.11 and the local TLS OIDC provider verified the server path, including wrong
verifier and redirect URI refusal, browser denial, expiry, replay, the same internal identity as
browser sign-in, preservation of a newer verified email, an organization write, and revocation
without affecting the browser session. The focused tests
passed three times with the race detector. The full PostgreSQL-backed Go race suite and vet passed.
The actual macOS Keychain adapter saved, updated, retrieved, and removed a synthetic credential.
Temporary PostgreSQL shutdown and removal of the Keychain entry were confirmed. The binary
cross-built for macOS and Linux on `arm64` and `amd64`. Live Linux Secret Service and managed
provider/public HTTPS ingress remain unverified.
[CLI tests](../../cmd/sema-app/auth_test.go) · [OIDC tests](../../pkg/appapi/hosted_identity_test.go)
