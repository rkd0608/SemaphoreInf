# Local GPU type quotas and fleet fairness

2026-11-15. [ADR-071](../adr/0071-gpu-type-quotas-and-fleet-fairness.md) describes the operator
policy and allocator order. Migrations [0044](../../infra/migrations/0044_org_gpu_type_limits.sql)
and [0045](../../infra/migrations/0045_prepared_fleet_order.sql) add the typed settings and an
index for finding each organization's latest allocation intent.

| Check | Observed result |
| --- | --- |
| Typed quota across clusters | An ambiguous H100 create in one cluster blocked another H100 create from the same organization in a second cluster before it reached the provider. An L40S allocation was still admitted. |
| Release and reconciliation | A failed terminate and a successful retry both held H100 quota. A later reconciliation observed terminal state and the next H100 allocation was allowed. The operator view reported live reservations by type. |
| Partial policy changes | The operator API set separate caps, cleared just the H100 cap, preserved the L40S cap and refused a null value. |
| One free slot after controller restart | The organization that had yet to receive an allocation got the slot from the durable ledger order, despite the incumbent's two apps sorting earlier by name. |
| Two free slots during one scale pass | Two organizations with unmet demand each received one worker. |

The targeted PostgreSQL scenarios passed three runs with the race detector. The full
`go test -race ./...` suite and `go vet ./...` passed. The test job stopped PostgreSQL and
settled its registration.

The GPU scenario used a seeded exact revision in the disposable directory and an injected
provider. The organization deployment API still admits CPU revisions only. No GPU launch,
device validation or live cloud quota was exercised.
