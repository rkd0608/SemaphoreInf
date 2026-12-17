# Model APIs activation contract

Model APIs and prepaid billing are optional. Without `SEMA_MODEL_CATALOG`,
`GET /v1/orgs/{org}/capabilities` reports `model_apis: false` to authorized org
readers. The console hides their navigation and explains the disabled state on
bookmarked routes. A capability read failure offers retry; it does not imply activation.
No upstream address, catalog secret or payment credential appears in this response.

**Proposed amendment (2026-12-17, [ADR-152](adr/0152-model-catalog-revisions-licences.md) §9,
awaiting review):** a realtime catalog entry may name a pinned *stock* open engine or reference code
instead of a Semafore engine when it is marked `serving_tier: preview` and carries its conformance
table and benchmark. Every other requirement below still applies. The catalog moves to PostgreSQL
with this file as a seed; `/v1/realtime` is specified in [ADR-151](adr/0151-realtime-speech-api.md).

Before enabling a pilot, review the actual selected catalog with the operator.
It must identify the exact Semafore engine/version, supported voices/languages,
maximum input, sample rate and per-character price. Its private upstream must
implement the selected streaming WAV contract: a valid supported WAV header,
incremental nonempty PCM audio, and a complete valid ending. A readiness check
must exercise that exact route and safe failure behavior. Do not substitute a
fixture URL or mark an untested real engine live. Only the catalog's public fields
are returned to customers.

No deployed engine or payment configuration is currently qualified by the local
checks. Activation retains [Q05 and the other release gates](verification/audit-release-gates-20261215.md),
including a reviewed real-engine catalog, approved Stripe test-mode lifecycle,
idempotent top-up, useful audio, charge/refund and outage reconciliation. Credentials
remain in the process environment. This document does not authorize a live or paid run.

Billing history uses authenticated keyset pages at
`GET /v1/orgs/{org}/billing/charges?cursor=OPAQUE`. Each response has `charges`
and optional `next_cursor`; an empty cursor ends the statement. Equal timestamps
are ordered by entry ID. Every page reauthorizes the organization. The console
collects all pages before showing a completed statement; later failures are errors,
and its explicit 100,000-row/10,000-page limit directs larger exports to API paging.
