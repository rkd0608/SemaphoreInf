# Local prepared worker capability verification

2026-11-16. [ADR-081](../adr/0081-prepared-worker-capabilities.md) was exercised with
PostgreSQL, an injected provider, and a simulated EC2 HTTP transport at base
`ddae5d495639` plus the working-tree provider changes.

| Check | Observed result |
| --- | --- |
| Shared placement | The allocator refused prepared revisions missing VM isolation, private networking, worker identity or a pinned worker image. The active and staged mismatch cases left zero allocation rows and made zero provider calls. The scaler counted incompatible revisions and kept running. |
| Transport | A staged WebRTC revision was refused without UDP. Under the same profile, the matching active WebSocket revision proceeded. Simulated EC2 accepted its WebRTC configuration after the ICE port was enabled. |
| Direct EC2 launch | The adapter refused a prepared request with no app spec or an unsupported cache volume before contacting the provider. It also rejected a WebRTC spec missing its app ICE port. Existing exact GPU matching and zone checks passed. |
| Cache volumes | An incompatible allocator configuration failed before joining. The existing cache-volume tests passed leasing, ownership, cleanup and retention with a capable injected provider. |
| Billing | A named profile loaded its declared increment and minimum. An invalid increment was refused, and the legacy EC2 profile reported unknown billing granularity. |

The focused race suite and vet passed. The first full serialized race run failed
when Docker could not start the existing isolated TLS media fixture's egress
forwarder. Docker events confirmed the fixture containers were removed. The
isolated TLS case and the final placement checks then passed together without
changing the media fixture. The wrappers confirmed cleanup. Live provider
networking, identity and GPU behavior remain in the hosted gates.
