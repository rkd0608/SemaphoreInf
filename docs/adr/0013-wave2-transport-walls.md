# ADR-013 — Wave-2 Transport Walls (client WS, gateway↔runner mesh)

Status: Accepted (2026-11-03, coordinator — pre-conditions for Wave 2, plan 08 §2)

## Context
Wave 2 runs three parallel single-writer lanes (Gateway ∥ RunnerAgent ∥ Adapter). Per plan 08 §3.1
agents coordinate through contracts, not conversation: the wall must be named BEFORE they spawn.
Wave 1 landed the typed vocabulary (`protocol/proto/semaphore/session/v0/`, oneof
`platform_event`) — this ADR fixes where each wall lives.

## Decision
1. **Outer wall (client-facing):** `WS /v1/realtime/{session}` carries OpenAI-Realtime-aligned JSON
   events. The gateway mints the vendor JSON FROM typed `sessionpb.Envelope` — the protobuf file
   stays the source of truth (plan 08 §4 protobuf row). Platform extensions use the typed kinds:
   `session.resumed`, `session.state_lost{reason}`, `session.taken_over`, create/quote errors carry
   `rejection_code`. No third kind vocabulary is invented client-side.
2. **Mesh wall (gateway↔runner, gateway↔cp):** generated `semaphore.session.v0.Envelope` over
   gRPC streaming in production shape. Dev/tests use a sealed in-memory link with the exact same
   Envelope contract. Each lane codes only against generated types + its own narrow interface
   (`pkg/gateway` link seam; `runner` client seam). No lane imports the other.
3. **Media:** client chunk bytes stay opaque (`payload_json`); gateway stamps `seq` + monotonic
   `session_clock_ns` (wall-clock-free monotonic source) before relay.
4. **`playback.ack`** arrives as OpenAI-style event → gateway parses → typed `PlaybackAck` envelope
   → runner merges into the playback ledger keyed
   `(chunk_start_seq, chunk_end_seq, played_through_clock_ns)` → history commit = committed (heard)
   range only (ADR-011, I6).
5. **Metering ticks** flow runner→gateway→ingest; `lease_epoch` re-validated at ingest (F20/I1).
6. **Epoch filter:** gateway keeps session→current-epoch from the directory `Ledger` client
   interface (`pkg/directory/ledger.go` — MemLedger is the test authority). Stale-epoch traffic:
   inert drop + `stale_epoch_elected` counter (F19/I1), never an error to the client stream.
7. **Adapter wall unchanged:** capability flags only (ADR-006); the engine sidecar speaks the
   documented vLLM-Omni surfaces; conformance G1–G7 (plan 05 §4) proves the boundary.

## Consequences
Any Wave-2 lane contradicting this naming is a merge-gate failure, not a negotiation. Wave 3
schedulers/billing consume these names unchanged. Vendor JSON mapping table lands with the gateway
(PR gate evidence), so the TS/py SDKs generate against types, not prose.
