# Local organization admission and deployment limits

2026-11-15. Scope follows [ADR-070](../adr/0070-admission-and-staged-deployment-limits.md).
Migrations [0042](../../infra/migrations/0042_org_queue_limits.sql) and
[0043](../../infra/migrations/0043_org_staged_deployment_limits.sql) add nullable operator
limits. Existing policies keep their previous behavior until an operator sets a cap.

| Check | Observed result |
| --- | --- |
| Two gateways at an app's queue cap | With one slot available, two concurrent grant requests produced exactly one waiter and one refusal. A retry of the queued grant reused the existing entry. |
| Organization queue spanning two apps | Grant and non-grant waiters shared the cap. An expired waiter freed space and the previously refused grant could queue. Clearing the organization cap preserved the app cap. |
| Session API and gateway | The operator could set and clear `max_queued`. A tenant owner and a negative value were rejected. A second WebSocket connection received HTTP 429 while the original waiter remained queued. |
| Concurrent staging across two apps | One candidate staged, the other was refused. Retrying the first request returned the same operation, replacing its candidate used the same slot, and cancelling allowed the other app to stage. The fleet view reported the staged count. |
| Fleet limits API | The operator could set, partially update, read and clear the staged-deployment cap. Negative values were refused. |

The first repository-wide run caught a missing allocation migration in the new deployment
test fixture. After correcting the fixture, `go test -race ./...` passed with a disposable
PostgreSQL 17 instance, and `go vet ./...` passed. The registered wrapper confirmed PostgreSQL
stopped and settled the job. Optional suites requiring MinIO, prepared Docker workers, or
browser media were outside this run.

Per-GPU-type quotas and fairness across organizations competing for cluster capacity remain
open in CORE-05b.
