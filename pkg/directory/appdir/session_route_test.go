package appdir

import "testing"

func TestSessionRouteFollowsTheProtocol(t *testing.T) {
	for _, tc := range []struct{ protocol, path, want string }{
		{"websocket", "/ws", "/v1/apps/game/sessions"},
		{"", "", "/v1/apps/game/sessions"},
		{"http_stream", "/v1/chat/completions", "/v1/apps/game/stream/v1/chat/completions"},
		{"http_stream", "generate", "/v1/apps/game/stream/generate"},
		{"webrtc", "/", "/v1/apps/game/webrtc-sessions"},
	} {
		if got := SessionRoute("game", tc.protocol, tc.path); got != tc.want {
			t.Errorf("%q %q: got %q, want %q", tc.protocol, tc.path, got, tc.want)
		}
	}
}
