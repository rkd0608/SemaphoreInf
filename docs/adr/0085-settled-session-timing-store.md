# ADR-085 Settled session timing store

Accepted 2026-11-16 for the first OPS-08 slice. Keep a versioned client
observation for a settled, grant-pinned organization session. This store is
separate from the admission, signaling and media paths.

- A trusted operator submits up to 32 typed observations in a request of at
  most 24 KiB. Version 1 accepts only fixed numeric timing fields and the
  workload digest. It accepts no payload, app output, media, colors, identities
  of end users, or caller-defined labels. Missing optional timing is absent.
- Bind each insert to the authoritative usage row, pinned revision, revision
  transport, and organization and app tuple in one transaction. A repeated
  identical observation is idempotent; changing a stored sample fails. An
  unresolved session or mismatched tuple rolls back the batch. The store
  reports operator-supplied measurements, not independent timing attestation.
- Read one row by its session in the organization app route. Reuse
  `usage:read`, including app-scoped keys. Usage minutes in the response come
  from the settled ledger. There is no cross-tenant read or aggregation route.
- The cutoff is 720 hours from the settled end. Expired rows cannot be
  read or ingested. The controller physically purges at most 256 expired
  observations per maintenance pass with a short timeout. Deleting the
  authoritative usage row or revision also removes its observation.
  Expiring timing evidence does not delete usage. W0 copies its own sanitized
  evidence and operator receipt out before destroying the environment.

Allocation profiles, decision observations, bulk export and permissioned
cross-tenant learning remain separate later slices.
