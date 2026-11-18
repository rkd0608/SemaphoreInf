# ADR-092 — CLI sessions last while they are used

Accepted, 2026-11-18 (user decision). Related: [ADR-091](0091-worker-self-enrollment.md),
[Plan 20](../plan/20-local-end-to-end.md).

## Context

`sema-app auth login` exchanges a browser sign-in for a `cli_` bearer token. The token had the
same lifetime as a browser session: **30 minutes from sign-in, never renewed**. A browser can
renew silently through the identity provider's cookie. The CLI cannot, so a person had to sign
in again every half hour, even mid-deploy.

The first staging suite run (2026-11-18) hit this. The six capacity workloads passed. Then
every later call returned HTTP 401, 29.5 minutes after sign-in, and eleven workloads failed
in under a minute.

Developer CLIs keep a person signed in for weeks:
- the GitHub CLI stores an OAuth token that does not expire;
- Modal issues a token pair that lasts until it is revoked;
- cloud CLIs hold a refresh token.

In each case, a long-lived credential is safe because it is stored hashed, can be revoked,
and is checked against current permissions on every request.

## Decision

- **A CLI session has an idle expiry of 14 days and an absolute cap of 90 days from sign-in.**
- **Each authenticated request renews the idle window, at most once an hour, never past the
  cap.** Renewal happens in the same statement that resolves the session, so a used session
  never lapses and an unused one ends on its own.
- The token stays an opaque random value, stored only as a hash. Membership, role and the
  organization's state are still checked on every request, so a removed member loses access at
  once.
- `sema-app auth logout` still deletes the session.
- **A browser session is unchanged**: a 30-minute cookie, renewed by signing in again through
  the identity provider.

Migration 0055 adds `kind`, `issued_at` and `absolute_expires_at` to
`app_hosted_human_sessions`. Existing rows become browser sessions and keep their expiry.

## Consequences

- A person signs in once per machine and stays signed in while they use the CLI.
- Long harness runs no longer need a session refresh. The suite still signs in again after
  15 minutes for a target running an older API.
- Disabling a person at the identity provider does not end an existing CLI session. Removing
  them from the organization does. Built since in [ADR-097](0097-hosted-session-revocation.md):
  - an operator route that revokes every session of a subject;
  - `auth sessions` to list and revoke sessions per device.
- Prefer service keys for unattended automation; a CLI session belongs to a person.
