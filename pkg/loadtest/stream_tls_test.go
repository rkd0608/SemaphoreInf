package loadtest

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestStreamDialPreservesConfiguredTrustRoots(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Semaphore-Session-ID", "0123456789abcdef0123456789abcdef")
		_, _ = w.Write([]byte("chunk"))
	}))
	defer server.Close()
	previous := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = previous })
	response, _, err := streamDial(t.Context(), Workload{GatewayURL: server.URL}, "fixture-key", "application/json", []byte("{}"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		t.Fatal(response.StatusCode)
	}
}
