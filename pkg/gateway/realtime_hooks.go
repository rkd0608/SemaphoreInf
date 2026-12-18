package gateway

import (
	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/realtime"
)

// relayHooks let a /v1/realtime session watch the relay without reading it: which direction a
// message went and when (ADR-151 §8.1, §11.1). Every method is safe on a nil receiver, which
// is every other session.
type relayHooks struct {
	// onFrame runs as each message starts, before its bytes are copied: side is "client"
	// (client → app) or "upstream" (app → client). It must not block.
	onFrame func(side string)
	// end delivers a platform end reason decided by the session's own timers.
	end <-chan string
	// clientIdle replaces the relay's either-direction idle timer: the hooks enforce idle on
	// client frames only.
	clientIdle bool
	// adapterReasons records the adapter's own end reasons from its close frame (§8.3).
	adapterReasons bool
}

func (h *relayHooks) frame(side string) {
	if h != nil && h.onFrame != nil {
		h.onFrame(side)
	}
}

func (h *relayHooks) ownsIdle() bool { return h != nil && h.clientIdle }

func (h *relayHooks) ended() <-chan string {
	if h == nil {
		return nil
	}
	return h.end
}

// upstreamReason reports whether the app's close names an end reason the gateway records as
// given: an adapter's model_error (1011) or unjoined.
func (h *relayHooks) upstreamReason(code websocket.StatusCode, text string) bool {
	if h == nil || !h.adapterReasons {
		return false
	}
	switch text {
	case realtime.ReasonModelError:
		return code == websocket.StatusInternalError
	case realtime.ReasonUnjoined:
		return true
	}
	return false
}
