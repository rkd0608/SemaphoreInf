# Native event consumption verification

2026-11-04. Local CPU/protocol fixtures, Postgres and S3/KMS emulator only; no GPU spend or upload.
[ADR-026](../adr/0026-native-event-consumption-receipts.md).

Implemented gateway -> generated ConfirmEmission RPC -> independently authorized agent -> real Python
process -> native session.event_ack. Audio receipts still populate playback emission evidence, while
all journaled output types participate in consumption ordering. Event receipts cannot advance heard
playback. The direct GPU probe now explicitly acknowledges its own consumed events too.

## Verification

- An actual localhost WebSocket receives the native event ACK only after the consumer confirms output.
  A control event advances native consumption but leaves the heard frontier at zero.
- Gateway checks cover stamped control/audio/terminal receipts and no client exposure/RAM replay entry
  after receipt failure. Client attempts to send engine journal controls or raw native playback aliases
  are rejected before relay.
- RPC checks cover current and stale epochs, invalid/unstamped receipts and the existing mutual-TLS
  peer-role boundary. An older agent lacking the dedicated method causes an explicit terminal gap.
- Runner tests reject forged, reordered, duplicate and ungenerated receipts; processing 3,000 confirmed
  events leaves no pending journal entries. A 1,024-event unconfirmed backlog is bounded and fails on
  overflow. This is local safety evidence, not real-engine journal retention measurement.
- Native gaps and resync/expired/replaced/closed events fail explicitly. Handoff is rejected while
  native output remains unconfirmed; after confirmed consumption it uses the accepted native cursor.
- Existing real process streaming, watchdog/fencing, native close, separate-service lifecycle/media,
  encrypted storage and Postgres tests pass in the full local race suite. No remote CI result or GPU
  conformance pass is claimed.

Final local coverage floors pass: agent 85.9%, agentrpc 85.6%, gateway 79.1%, runnerlink 78.7%,
directory 86.0%, checkpoint 93.3%, sessions 84.0%, placement 97.6% and admission 100%.
Python checks pass: 61 adapter/bench tests and 40 validation tests. Go/Python lint/format and
protobuf lint/breaking checks pass. Generated bindings are included in the change.
The disposable receipt-test database was removed and the temporary local Postgres server stopped
after verification; the native/Python/RPC fixtures had already exited.

This does not add a GPU pause/export/import operation, restore missing model tensors, prove private
heard context, authenticate measured admission profiles, or make replay durable across gateway loss.
The full seal preflight remains blocked. The user chose full prerequisites before any new paid baseline;
the recorded allowance and reservations are unchanged.
