# ADR-097 — People list and revoke their sessions; operators revoke a subject's

Accepted, 2026-11-18 (user direction, staging fix plan item 6; the ADR-092 follow-up). Related:
[ADR-092](0092-long-lived-cli-sessions.md).

## Context

ADR-092 made a CLI session last 14 idle days, renewed on use, capped at 90 days. Disabling a
person at the identity provider does not end such a session, and a person could not see or end
the sessions on their other machines. ADR-092 left both open.

## Decision

- **Session IDs.** A hosted session is named `hs_` plus the first 24 hex digits of its stored
  token hash. The ID cannot be turned back into a token, needs no new secret, and works for
  sessions issued before this change.
- **What is shown:** ID, kind (`browser` or `cli`), device label, sign-in time, last renewal,
  expiry, absolute cap, and whether it is the session making the request. Expired sessions are
  not listed.
- **Device label.** `sema-app auth login --device NAME` stores a label; without it the label is
  the CLI's OS and architecture (for example `darwin/arm64`), never the hostname, which can
  name a person. Labels are 1 to 64 characters of letters, digits, space and `._/-`; anything
  else is refused.
- **Your own sessions** (any hosted session credential, browser cookie or CLI token):
  - `GET /v1/auth/sessions` lists them; `sema-app auth sessions` prints them.
  - `DELETE /v1/auth/sessions/{id}` ends one; `sema-app auth sessions revoke ID`. Another
    person's ID, or an unknown one, is 404 either way, so IDs cannot be probed.
  - `POST /v1/auth/sessions/revoke-others` ends every other one; `sema-app auth sessions
    revoke --others`. Revoking the current session is the same as `auth logout`, and the CLI
    then forgets its stored token.
- **Operator:** `POST /v1/operator/hosted-sessions/revoke` with the admin token and exactly one
  of `subject` or `email` ends every hosted session of that identity at once, browser and CLI.
  An email names every identity with that address (one per identity provider). The reply lists
  the subjects and how many sessions ended. Organization membership is not changed.
- Migration 0057 adds `label` and `last_used_at`. Renewal (at most hourly) updates
  `last_used_at`, so the shown time is accurate to an hour.

## Consequences

- A lost laptop's session can be ended from another machine, and an operator can cut off a
  person at once without touching their organizations.
- The operator route is the response to disabling someone at the identity provider; nothing
  synchronizes the two automatically.
