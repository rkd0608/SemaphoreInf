# Local app fleet budget verification

2026-11-15. [ADR-072](../adr/0072-app-fleet-budgets.md) defines the operator API and the
transaction boundary.

| Check | Observed result |
| --- | --- |
| Independent limits across clusters | A GPU allocation in one cluster exhausted the app's GPU cap in a second cluster. A sibling app could still allocate. The organization allocation cap then refused another allocation for that sibling. |
| App cost and usage | The app's hourly cap refused a new allocation. The scoped operator view included only that app's GPU and hourly reservations. |
| App create rate | A confirmed release freed the live allocation while its create still counted for one minute. A new create was allowed after the recorded attempt aged out. |
| Operator API and staging | Tenant credentials and foreign org/app pairs were refused. An app policy patch preserved other fields and the organization policy. The staged deployment cap still applied across the organization when an app fleet policy existed. |

The targeted tests passed three times with local PostgreSQL and an injected provider. The
full Go race suite and vet passed. The test wrapper confirmed PostgreSQL shutdown and settled
its registration. The GPU settings were exercised on a seeded revision through the allocator
with the injected provider. Hosted GPU deployment remains a separate qualification.
