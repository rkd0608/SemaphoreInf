# ADR-026 - Native event consumption receipts

Status: Implemented and locally verified, 2026-11-04. No new GPU qualification evidence.

The pinned duplex contract uses session.event_ack to trim its resume journal. Native receipt,
gateway acceptance, client delivery and heard playback are distinct boundaries. The real process
previously never acknowledged consumed engine events, risking retained journal growth during long runs.

## Decision

- Track bounded pending native event identities/digests for control/text and audio output. The gateway
  returns a stamped receipt through a dedicated authenticated ConfirmEmission RPC, the existing exact
  lease/attachment checks and the agent's execution lock. The real runner verifies payload identity
  and ordering before sending the cumulative native event acknowledgement.
- Do not confuse receipt with playback. Only typed client playback acknowledgements advance the heard
  frontier or committed audio history. A control-event receipt cannot declare audio heard.
- Use a separate RPC and process command for receipts. New clients talking to an older agent fail
  closed with an explicit gap; they cannot fall back to injecting a control receipt as engine input.
- Reject supervisor-owned engine journal/close controls and raw playback aliases at client ingress,
  and defend the same boundary in the real process. Session resume remains the authenticated platform
  operation; it cannot be forwarded as an arbitrary native input command.
- Require the next generated event's digest and identity. Reject forged, duplicate, skipped and stale
  receipts. Bound unconfirmed events at 1,024. In strict production mode, sequence gaps and terminal
  native resync/expired/replaced/closed conditions terminate delivery rather than pretending continuity.
- Native handoff uses the confirmed frontier and refuses pending output. The current binding still
  lacks a quiesce barrier, so concurrent generation can make a handoff fail; no lossless handoff claim
  or full state export/import follows from these receipts.
- The GPU probe acts as its own final consumer and now acknowledges every consumed native event.
  It retains the existing simulated-player and mocked-authority qualification limits.

Gateway acceptance currently precedes storage in its bounded RAM replay buffer/client send. This
provides a live-resident consumption boundary, not durable cross-gateway replay or client-delivery
proof. A gateway crash/uncertain receipt is still an explicit recovery gap. Never use the native
confirmed frontier as a substitute for a durable output ledger or heard-context proof.

Evidence: [native receipt verification](../verification/native-event-receipts.md).
Primary contract: [v0.32.0 event catalogue](https://docs.vllm.ai/projects/vllm-omni/en/v0.32.0/serving/realtime_duplex_api/#client-to-server).
