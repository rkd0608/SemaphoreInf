package loadtest

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func directWorkload(direct string) Workload {
	return Workload{
		App: "echo", GatewayURL: "wss://api.example.test/v1/apps/echo/sessions", DirectWebSocketURL: direct,
		Sessions: 3, Concurrency: 1, ArrivalIntervalMS: 500, SessionSeconds: .3, DialTimeoutS: 2,
		Profile: &Profile{Arrival: "fixed", Seed: 23},
		Probe:   Probe{Media: []Message{{Text: "echo"}}, CadenceMS: 100, FirstMedia: FirstMedia{TextContains: "echo"}, EchoTiming: true},
	}
}

func TestDirectEndpointAdmitsRemoteWSSAndLoopbackWSOnly(t *testing.T) {
	for _, tc := range []struct {
		url string
		ok  bool
	}{
		{"wss://89.169.122.240:8765/echo", true},                // a benchmark's raw container (plan 23)
		{"wss://raw.example.test/echo", true},                   // any host over TLS
		{"ws://127.0.0.1:8765/echo", true},                      // the local fixture, as before
		{"ws://89.169.122.240:8765/echo", false},                // plain text to a remote host
		{"wss://user:pw@raw.example.test/echo", false},          // credentials
		{"wss://raw.example.test/echo?x=1", false},              // query
		{"wss://raw.example.test/echo#f", false},                // fragment
		{"https://raw.example.test/echo", false},                // not a WebSocket URL
		{"wss:///echo", false},                                  // no host
		{"wss://api.example.test/v1/apps/echo/sessions", false}, // the gateway itself
	} {
		err := directWorkload(tc.url).Validate()
		if (err == nil) != tc.ok {
			t.Errorf("%s: valid=%v, want %v (%v)", tc.url, err == nil, tc.ok, err)
		}
	}
}

// The direct pass dials a TLS echo with no credential and no platform session ID, and pairs
// every index: the plan-23 shape, a raw same-GPU container served over wss.
func TestCompareDirectWebSocketOverTLS(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("the direct arm sent a platform credential")
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		for {
			kind, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			if err := c.Write(r.Context(), kind, data); err != nil {
				return
			}
		}
	}))
	t.Cleanup(server.Close)
	// What SEMA_CA_BUNDLE does in the CLI: the default transport trusts the raw certificate.
	previous := http.DefaultTransport
	transport := previous.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs, MinVersion: tls.VersionTLS12}
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = previous })

	w := directWorkload("wss" + strings.TrimPrefix(server.URL, "https") + "/echo")
	if err := w.Validate(); err != nil {
		t.Fatal(err)
	}
	echo := 4.0
	platform := make([]Result, w.Sessions)
	for i := range platform {
		value := echo + float64(i)
		platform[i] = Result{Index: i, Attempt: 1, Outcome: OutcomeOK, Timing: &Timing{MatchedEchoMS: &value}}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	comparison := CompareDirectWebSocket(ctx, w, platform, Generator{})
	if comparison == nil || comparison.GeneratorBound {
		t.Fatalf("no paired comparison: %+v", comparison)
	}
	for _, r := range comparison.DirectSessions {
		if r.Outcome != OutcomeOK {
			t.Fatalf("direct session %d over TLS: %s (%s)", r.Index, r.Outcome, r.Reason)
		}
	}
	if comparison.DeltaDistribution.Samples != w.Sessions || len(comparison.MatchedEchoDeltas) != w.Sessions {
		t.Fatalf("want %d paired samples, got %+v", w.Sessions, comparison.DeltaDistribution)
	}
}

// TestCompareDirectWebSocketAgainstExternalEcho runs the paired direct pass against a real
// echo endpoint, e.g. apps/echo/server.py with TLS_CERT/TLS_KEY (the plan-23 raw container):
//
//	SEMA_TEST_DIRECT_URL=wss://127.0.0.1:18765/echo SEMA_TEST_DIRECT_CA=cert.pem go test ./pkg/loadtest -run External
func TestCompareDirectWebSocketAgainstExternalEcho(t *testing.T) {
	endpoint, caFile := os.Getenv("SEMA_TEST_DIRECT_URL"), os.Getenv("SEMA_TEST_DIRECT_CA")
	if endpoint == "" || caFile == "" {
		t.Skip("set SEMA_TEST_DIRECT_URL and SEMA_TEST_DIRECT_CA to run against a real echo")
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		t.Fatal("no PEM certificate in SEMA_TEST_DIRECT_CA")
	}
	previous := http.DefaultTransport
	transport := previous.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = previous })

	w := directWorkload(endpoint)
	w.Sessions, w.SessionSeconds, w.ArrivalIntervalMS = 5, 1, 1500
	w.Probe.Media = []Message{{Text: "bench-echo"}}
	w.Probe.FirstMedia = FirstMedia{TextContains: "bench-echo"}
	if err := w.Validate(); err != nil {
		t.Fatal(err)
	}
	platform := make([]Result, w.Sessions)
	for i := range platform {
		v := 10.0
		platform[i] = Result{Index: i, Attempt: 1, Outcome: OutcomeOK, Timing: &Timing{MatchedEchoMS: &v}}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	c := CompareDirectWebSocket(ctx, w, platform, Generator{})
	if c == nil || c.GeneratorBound {
		t.Fatalf("no paired comparison: %+v", c)
	}
	for _, r := range c.DirectSessions {
		if r.Outcome != OutcomeOK || r.Timing == nil || r.Timing.MatchedEchoMS == nil {
			t.Fatalf("direct session %d: %s (%s)", r.Index, r.Outcome, r.Reason)
		}
		t.Logf("direct session %d matched echo %.2f ms", r.Index, *r.Timing.MatchedEchoMS)
	}
	if c.DeltaDistribution.Samples != w.Sessions {
		t.Fatalf("want %d pairs, got %+v", w.Sessions, c.DeltaDistribution)
	}
}
