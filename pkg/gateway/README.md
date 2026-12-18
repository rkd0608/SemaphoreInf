# Gateway (Wave 2)

Client WebSocket: `/v1/legacy-realtime/{session}`. Internal authority is `directory.Ledger`; runner output
cannot create epochs. Local `InMemMesh` and `ProcessMesh` use the generated Envelope contract.

| JSON type | Internal payload |
|---|---|
| `session.resume` | typed ResumeRequest (`resume_token`, `last_acked_seq`) |
| `playback.ack` | typed PlaybackAck (`chunk_start_seq`, `chunk_end_seq`, `played_through_clock_ns`) |
| media/text events | unchanged JSON in `payload_json` |
| `session.resumed` | typed ResumeAccepted |
| `session.state_lost` | typed StateLost with a reason code |
| `session.taken_over` | typed SessionTakenOver |

Output carries `session_id`, `lease_epoch`, `seq`, `session_clock_ns`. The gateway sends stamped audio
receipts back to the runner before client delivery, so playback acks can name actual output. Metering
is fenced independently and sent to an injected ingest sink, never to the client.

Buffers have a shared fixed frame limit (maximum WS frame 1 MiB). Lower priority is evicted first;
accepted delivery preserves sequence order. Resume requires authorization and runner rebind hooks,
retains the logical clock, and rejects replay cursors outside the bounded history. Process transport
has a five-second request deadline. Production gRPC/WebRTC and directory-watch optimization are not
certified by this local slice; authority consults currently favor correctness over unmeasured latency.
