# ADR-079 Resident WebSocket playback accounting

Accepted 2026-11-16 for an optional resident WebSocket runtime and player.

- An app enables `session.playback_accounting` alongside `session.resident_reconnect`.
  The gateway reads the flag from the pinned revision on admission and resume.
  Other revisions use the existing opaque path.
- The app sends a text event with `type: "playback.output"`, the current
  `attachment_epoch`, and a consecutive `seq` starting at 1 for each attachment.
  The app owns the remaining payload. The gateway advances its accepted prefix
  after writing the complete event to the client. An invalid tagged output
  ends the session and requires recycle.
- After playout, the client sends a text event with `type: "playback.ack"`,
  `attachment_epoch`, `chunk_start_seq`, and `chunk_end_seq`, using the range
  semantics of [ADR-011](0011-011-playback-ledger.md). The gateway consumes the
  event and accepts only a contiguous advance within what it has written on
  that attachment. Acknowledgments are client attestations of playout. Ordinary
  text and binary application messages continue through the gateway.
- After both copy loops stop, the trusted detach command carries the
  `playback.accepted_through` and `playback.played_through` prefixes. The runtime
  retains only the played prefix in recovered context and cancels or discards
  unplayed output through its own generation frontier. The receipt echoes the
  command and reports `generated_through`, which must cover the accepted prefix.
  Grace requires that receipt. The replacement uses a fresh attachment sequence
  and the retained context. The runtime owns engine turn cancellation.

This decision covers tagged WebSocket output. Opaque WebRTC media continues to use
[ADR-078](0078-webrtc-resident-reattach.md). Decoded media and real-workload playout
remain separate release evidence.
