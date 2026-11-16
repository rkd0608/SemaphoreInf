# Local CLI session lifecycle and reference clients

2026-11-15. [ADR-075](../adr/0075-organization-session-end.md) covers the API, key scope,
termination receipts and client behavior.

| Check | Observed result |
| --- | --- |
| Compiled organization CLI and live WebSocket | The CLI submitted an end request with an app-scoped service key. The admitting gateway ran separately from the control API. The reference Go client exchanged frames before the request and then received close 1000 with `ended_by_org`. PostgreSQL recorded one usage row and one audit event. Retrying returned the original timestamp and settled phase. |
| Authorization and migration replay | A mint-only service key, foreign organization member and mismatched app could not end the session. The first run exposed an earlier service-key check that rejected the new scope. The corrected migrations replayed with an end key already present. |
| Unattached WebRTC and failed revocation | The end request fenced ticket attachment. The attach-window sweep settled the hold with zero metered usage. A simulated TURN failure kept the receipt in `ending` until the reconciler confirmed revocation. |
| Interrupted gateway settlement | An interrupted PostgreSQL release retained the held slot. The gateway's retry path settled the usage exactly once. |
| CLI automation | A pending response was polled to settlement. A short deadline and canceled wait produced separate outcomes. Scoped HTTP error bodies and hostile redirects stayed out of result data. The artifact upload regression retained resumable offsets and digest-mismatch diagnostics. |
| Browser reference | Headless Chrome decoded red video from a Docker CPU fixture over TURN. A data-channel control changed the decoded video to blue. Organization end produced `disconnected/ended_by_org` and the relay confirmed closure. A fresh grant yielded `reconnecting`, `state_lost/new_session`, then `ready` and decoded video on a different ID. |
| Existing media regression | Direct UDP, egress-isolated UDP and egress-isolated TLS runs decoded video, survived quiet signaling and stopped receiving frames after normal settlement. The existing browser kept its peer open after the signaling close, so the stopped frames exercised the platform relay. |

The registered focused PostgreSQL run passed three times with the compiled CLI. The Go race
suite and vet passed with local PostgreSQL, MinIO, Docker and the compiled CLI. The wrappers
confirmed the local services, Chrome processes and labeled fixtures stopped.
Public ingress, the independent quickstart run and same-session continuity remain open.
