# Local organization CLI app status

2026-11-15. `sema-app app status --org <org> --name <app>` requests the runtime view
described in [ADR-074](../adr/0074-app-runtime-status.md).

| Check | Observed result |
| --- | --- |
| Active and desired revisions | The PostgreSQL test showed a prepared active revision alongside a candidate still preparing. |
| Slot eligibility | A ready replica with no gateway probe contributed zero available slots. Once the current generation passed its probe, one slot appeared. |
| App status permissions | An `apps:read` service key saw the candidate's failure phase and reason. The app output tail stayed out of the response. A foreign organization read was refused. |
| Cleanup | The status showed drain and zero available slots. After the replica was removed, provider cleanup stayed visible until reconciliation confirmed the allocation's release. |
| Compiled CLI | The CLI used a scoped service key against the local hosted-mode API and showed the active revision, one held session, zero available slots, and the draining allocation while the WebSocket still served on the CPU worker. |

The PostgreSQL scenario passed three race-enabled runs, the full Go race suite and vet passed,
and the compiled CLI passed against local PostgreSQL, MinIO and two Docker CPU workers. The
first compiled run used a credential the hosted-mode server correctly refused. The final
run used the fixture's `apps:read` service key. Both wrappers confirmed cleanup.

This closes the local status slice of CLI-07. Hosted preflight and public ingress verification
remain open.
