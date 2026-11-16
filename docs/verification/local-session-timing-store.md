# Local session timing store

2026-11-16, first OPS-08 slice under [ADR-085](../adr/0085-settled-session-timing-store.md).

`POST /v1/operator/session-timing` accepts an operator batch of settled
observations. `GET /v1/orgs/{org}/apps/{app}/telemetry/sessions/{session}`
returns a single observation for an authorized usage reader. The W0 runner
submits only the typed timing fields from its completed fixture and usage
join, and records the receipt before teardown.

The local acceptance used a real WebSocket grant, two gateways and
PostgreSQL. The denied requests covered operator-only ingest, unknown
payload fields, the 32-observation limit, and
transport or revision mismatch. A missing member of a batch undid its
neighbor's insert. Identical replay kept one observation; a different
sample conflicted. A usage reader could retrieve the row, while a foreign
organization, the wrong app scope and a mint-only key could not. The
retention check hid and then purged an expired observation while leaving
its usage row intact.

Go race tests with disposable PostgreSQL and MinIO, Go vet, and the
simulated W0 receipt path passed. Hosted retention scheduling and live W0
remain open. No promise attainment, decisions or cross-tenant aggregate is
derived from this local work.
