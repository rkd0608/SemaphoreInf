# Local graceful operator worker release

2026-11-15. The operator request and status endpoints follow
[ADR-073](../adr/0073-graceful-operator-worker-release.md). The proof used PostgreSQL,
loopback MinIO, two compiled prepared CPU workers with Docker, and a local process provider.

| Check | Observed result |
| --- | --- |
| Authorized release | The API refused the organization credential. The operator received HTTP 202 and a durable receipt. A retry returned the original timestamp. |
| Pinned session | The operator requested release while a WebSocket was pinned to the active worker. The API reported `draining` and the session still echoed after a controller pass. Closing the client let the worker stop and report cleanup. |
| New admissions and claims | The PostgreSQL scenario refused admission despite a spare slot, refused a fresh worker claim, and prevented the old replica from starting another recycle. The session settled once with its normal close reason. |
| Restart and unknown allocation | The controller discovered the drain after restart. A release requested during an ambiguous create held capacity until adoption, rejected late enrollment, and settled without a second create. |
| Confirmed release | The directory reported `cleanup_pending` and held quota until provider confirmation. The compiled worker recorded its stop receipt. The provider confirmed termination, the API reported `stopped`, and the container, volume, and network checks found nothing left. |

The PostgreSQL release cases passed three race-enabled runs. The full Go race suite and vet
passed. The separate compiled-worker race test passed. After the stop receipt, the compiled
worker's final shutdown report was refused by the revoked credential, as expected by the
existing test. The wrapper independently verified worker exit, PostgreSQL and MinIO shutdown,
and Docker cleanup and settled both local runs.

Hosted provider qualification and real GPU recycle evidence remain open.
