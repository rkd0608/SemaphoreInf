package sessionclient

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"
)

func TestDialWebSocketRefusesRedirectAndRedactsResponse(t *testing.T) {
	var redirected atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Store(true)
	}))
	defer target.Close()
	grant := "sg_" + strings.Repeat("a", 64)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+grant || strings.Contains(r.URL.String(), grant) {
			t.Error("grant must travel only in the authorization header")
		}
		w.Header().Set("Location", target.URL+"/"+grant)
		w.WriteHeader(http.StatusTemporaryRedirect)
		_, _ = w.Write([]byte(grant))
	}))
	defer gateway.Close()
	_, _, err := DialWebSocket(t.Context(), "ws"+strings.TrimPrefix(gateway.URL, "http"), grant)
	var upgrade UpgradeError
	if !errors.As(err, &upgrade) || upgrade.Status != http.StatusTemporaryRedirect || strings.Contains(err.Error(), grant) || redirected.Load() {
		t.Fatal("redirect target or response data escaped the handshake")
	}
}

func TestCloseOutcome(t *testing.T) {
	for _, scenario := range []struct {
		code       websocket.StatusCode
		peerReason string
		state      string
		reason     string
	}{
		{websocket.StatusInternalError, "replica_lost", StateLost, "replica_lost"},
		{websocket.StatusNormalClosure, "ended_by_org", Disconnected, "ended_by_org"},
		{websocket.StatusAbnormalClosure, "private peer detail", Disconnected, "connection_lost"},
	} {
		state, reason := CloseOutcome(websocket.CloseError{Code: scenario.code, Reason: scenario.peerReason})
		if state != scenario.state || reason != scenario.reason {
			t.Fatalf("close %d returned %s/%s", scenario.code, state, reason)
		}
	}
}
