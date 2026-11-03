// Command sema-gateway is the regional edge: WS/WebRTC termination, jitter buffering,
// media-lead sampling, playback.ack ingestion, lease_epoch filtering, bounded per-session
// buffers, and control-plane RPC (plan 02 §11).
//
// Stateless per connection; sessions pinned by consistent hash on session_id. Gateways hold
// no authoritative state and are replaceable at any time (F3/F4 in plan 06).
package main

import (
	"log/slog"
)

func main() {
	slog.Info("sema-gateway starting", "phase", "wave-0-scaffold", "stateless", true)
}
