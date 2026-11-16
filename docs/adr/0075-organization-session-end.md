# ADR-075 Organization session end and client session outcomes

Accepted 2026-11-15 for the CLI-08 local session lifecycle.

- `POST /v1/orgs/{org}/apps/{app}/sessions/{session}/end` authorizes the organization,
  app and session in the same transaction. Owners and admins can end sessions. An app-bound
  `sessions:end` key can end sessions for its app. The key carries that single scope. Grant
  issuance continues to use a separate `sessions:mint` key.
- The session row stores the first request timestamp alongside its audit event. Retrying
  returns the same request and current settlement state. Session IDs from a different app or
  organization return the same response as an unknown session ID.
- The request fences further attachment, dialing and connection receipts. The owning
  gateway observes the request on its normal tick and closes both transports before releasing
  the hold. A failed settlement is retried while the gateway lease is live. The existing
  directory fence settles abandoned gateway or replica sessions. `ended_by_org` is the
  authorized end reason when the transport settles normally. An unattached WebRTC ticket
  is refused immediately and its hold settles at the attach deadline without metering.
- HTTP 202 with phase `ending` covers an outstanding transport or TURN closure. HTTP 200
  with phase `ended` confirms settlement and any recorded TURN revocation. A session that
  ended independently retains its recorded reason. `session end --wait` polls the same
  idempotent request up to the caller's deadline.
- The reference clients keep signaling and application frames app-owned. Their base-tier
  reconnect creates a fresh session with a fresh grant and reports lost state. Failed or
  interrupted commands keep diagnostics on stderr. JSON results retain the existing API
  envelopes and credential-issuance commands still return their one-use tokens or keys.

Migration 0048 records the request. The key-scope checks in migrations 0017 and 0022 both
accept the new scope because this migration runner replays the schema statements on subsequent runs.
