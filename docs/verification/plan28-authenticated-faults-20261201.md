# Plan 28 authenticated local fault workloads

2026-12-01 ET. The existing `stack.py run` entry point exercised the compiled
CLI, Auth0 test sign-in, the TLS edge, two durable gateways, the controller,
Docker prepared Echo workers, MinIO and PostgreSQL. Both workloads use 40
six-second WebSocket sessions with concurrency four. The stack uses the local
machine provider and worker ingress dialing.

## Initial failure and correction

Run `20261201-1347-53df` served 38 sessions. Two in-flight sessions on the
killed worker ended with WebSocket close code `1014`, all 32 requests after it
stopped serving succeeded, and all 40 usage rows matched. The replacement was
ready after 107.3 s. The suite stopped before the database workload because
suspension timed out waiting for workload release. Local teardown passed and
the harness settled the run.

The authenticated status showed `admission_mode=suspended`,
`traffic_phase=cleanup_pending`, no sessions or replicas serving, no open
allocations and `cleanup_pending_allocations=0`. PostgreSQL showed one replica
with `state=lost`, `held=0`, a worker allocation with `state=terminated`,
and `inner_cleanup=unobserved`. The other two replicas were `removed` with
confirmed inner cleanup. The status query had counted every lost replica as
unreleased, including the one with confirmed outer termination.

Suspension, app deletion and organization archival now use the same cleanup
criterion. A lost organization replica with zero held slots stops blocking
these operations when its matching non-orphan allocation reaches `terminated`.
The lost row and its inner cleanup evidence remain available. A lost replica
without matching provider confirmation still requires cleanup.

The private PostgreSQL regression exercises a worker lease expiry, a pending
provider release, the confirmed release, resume, app delete and organization
archive. It verifies that `state=lost` and `inner_cleanup=unobserved` survive.
All 10 targeted Go checks passed with race detection. All 436 offline localstack
Python checks passed with loopback access.

Initial stack receipt: `dist/localstack/runs/20261201-1347-53df/result.json`,
SHA-256 `e91db7e870e0f9d79f75b01a34077db536555c45f0f55a7c7d803489a9cb2bdf`.

## Corrected run

Run `20261201-1356-9242` passed both workloads in one signed-in suite. Neither
workload retried.

| Result | Worker kill | PostgreSQL restart |
| --- | ---: | ---: |
| Successful sessions out of 40 | 38 | 40 |
| In-flight victim losses with close code `1014` | 2 | 0 |
| Unexplained losses | 0 | 0 |
| Successful requests after the fault boundary | 32 | 32 |
| Matched usage rows | 40 | 40 |
| App suspension to verified release | 6.4 s | 6.4 s |

The maximum victim billing-end lag was 10.744 ms. The killed allocation was
released after 103.9 s and the replacement was ready after 106.3 s. During the
replacement wait, the victim allocation was still `running` with observation
`uncertain` and an empty create-operation handle, despite the earlier recorded
agent enrollment. The slow replacement remains visible in the evidence.

The local PostgreSQL container restart command took 0.6 s. Four sessions
overlapped it and every process survived. The four overlapping sessions and all
subsequent requests served, and the app recovered two ready replicas. This
qualifies the local container restart. The separate
[physical standby test](plan28-database-failover-20261201.md) establishes local
promotion with explicit connection resets. Hosted primary transition, DNS and
lease-expiring faults remain open.

The suite confirmed suspension with no open sessions, held slots or live
allocations, then verified empty local teardown. The supervisor checked for
owned processes and Docker containers, volumes and networks and settled the
job. The paid campaign draft remains `launch_ready=false`.

- Stack result: `dist/localstack/runs/20261201-1356-9242/result.json`,
  SHA-256 `883ea633365b993ad9fe4f22a811d2b8f9e3548b30cbf42b7f034ef00e559feb`.
- Worker-kill load: `worker-kill/load.json` in the same directory,
  SHA-256 `5bbb0e03cbae01574e0051f12304622605a122e299dea8c280174664f1f3d4e7`.
- PostgreSQL restart load: `postgres-restart/load.json` in the same directory,
  SHA-256 `5cb02bd078807f32876dc8f2760f4f1543f217cf73cbb39234c7b6f4eb832e78`.
- Compiled local binary: `bin/sema-app` in the same directory,
  SHA-256 `af63203de30bd0b23f35b8ea14bbb463c9556dbcbcfcd77b682275d90eb2b79f`.

Run the same workloads with the existing local stack command in a registered
operator session:

```sh
tools/with-test-identity.sh infra/validation/.venv/bin/python \
  infra/localstack/stack.py run --workload worker-kill,postgres-restart
```
