# ADR-032 — Fence worker payload publication by receive registration

Status: Experimental source implemented and CPU-tested, 2026-11-05. This is a worker receive
correctness fix, not a complete transfer drain, checkpoint capability or GPU qualification.

## Decision

The worker connector runtime is separate from the scheduler chunk adapter covered by ADR-031.
Its connector read can finish after request cleanup or replacement. The original async path checked
only whether the internal request ID remained registered; the full-payload path lacked that guard.
Consequently, an old read could publish into a replacement registration or recreate cleaned state.

Give every receive registration a process-local identity token. Capture request identity, token,
external binding and chunk cursor together under the ownership lock before I/O. Refuse an absent
registration without reading the connector or creating a defaultdict cursor. After I/O, check both
request identity and token before advancing the cursor, then again under the lock before accumulating
or publishing payloads. Cleanup removes the token. Reusing the same request object after cleanup
receives a new token; repeated registration of an active unchanged request preserves its token.
An external binding change also invalidates an in-flight read. Ignored completed/staged registrations
must not overwrite the active external binding.

The MiniCPM-o 4.5 pipeline declares a producer input-processing hook on its Talker stage and full
payload input on Code2Wav; the AR/generation runners initialize this connector runtime through
needs_omni_connector. This is a source path used by the qualification model.

## Proof boundary

The token is neither a platform lease epoch nor a portable transport/replay cursor. This fix does not
interrupt an in-flight read, prove thread drain, prevent an old peer from sending under a reused wire
key, establish durable delivery, or implement worker-wide resource absence. Those remain explicit
requirements before complete capture or safe capacity reuse. No new client protocol is introduced.

The source ledger now declares these transport owners, including pending work, live handles and
payload/frontier state. Declaring a persistence obligation does not implement its bounded codec.
The independent native absence verifier remains default-false. Full checkpoint/restore, exact image
attestation and integrated hardware qualification remain open.

See [CPU evidence](../verification/worker-receive-generation.md) and patch 0006 in engine/. No upstream
publication, image build, cloud call, source upload or paid compute is part of this change.
