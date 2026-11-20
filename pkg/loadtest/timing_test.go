package loadtest

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/gateway"
)

type echoTimingAuthority struct{ endpoint string }

func (a echoTimingAuthority) Acquire(context.Context, string, string) (appcontrol.Lease, error) {
	return appcontrol.Lease{
		ReplicaID: "slot", Endpoint: a.endpoint, SessionID: "platform-session",
		IdleTimeout: 3 * time.Second, MaxDuration: 5 * time.Second,
	}, nil
}
func (echoTimingAuthority) Connected(context.Context, appcontrol.Lease) error { return nil }
func (echoTimingAuthority) Release(context.Context, appcontrol.Lease, string, bool) error {
	return nil
}

func TestMatchedEchoKeepsPeerAndWorkerTimingSeparate(t *testing.T) {
	const handshakeDelay = 55 * time.Millisecond
	added := []time.Duration{110 * time.Millisecond, 230 * time.Millisecond}
	fixture := func(upgrade time.Duration, extra []time.Duration) *httptest.Server {
		var position atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				t.Error("fixture received a platform credential")
				http.Error(w, "unexpected credential", http.StatusBadRequest)
				return
			}
			index := int(position.Add(1)) - 1
			if index >= len(extra) {
				t.Error("unexpected extra fixture connection")
				http.Error(w, "extra connection", http.StatusBadRequest)
				return
			}
			time.Sleep(upgrade)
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
				if bytes.HasPrefix(data, []byte("echo:")) {
					// Matches first_media, but must never satisfy the exact echo timing.
					if err := c.Write(r.Context(), kind, []byte("echo-decoy")); err != nil {
						return
					}
					time.Sleep(5*time.Millisecond + extra[index])
				}
				if err := c.Write(r.Context(), kind, data); err != nil {
					return
				}
			}
		}))
		t.Cleanup(server.Close)
		return server
	}
	worker := fixture(handshakeDelay, added)
	direct := fixture(0, make([]time.Duration, len(added)))
	reg := prometheus.NewRegistry()
	metrics, err := gateway.NewAppMetrics(reg)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("z", 32)
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{
		Authority: echoTimingAuthority{worker.URL}, Metrics: metrics,
		Policies: []gateway.AppPolicy{{TenantID: "test", Token: token, Apps: []string{"echo"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	edge := httptest.NewServer(proxy)
	t.Cleanup(func() {
		_ = proxy.Close(context.Background())
		edge.Close()
	})
	w := Workload{
		App: "echo", GatewayURL: "ws" + strings.TrimPrefix(edge.URL, "http") + "/v1/apps/echo/sessions",
		DirectWebSocketURL: "ws" + strings.TrimPrefix(direct.URL, "http"),
		Sessions:           len(added), Concurrency: 1, ArrivalIntervalMS: 750, SessionSeconds: .5, DialTimeoutS: 2,
		Profile: &Profile{Arrival: "fixed", Seed: 9},
		Probe:   Probe{Media: []Message{{Text: "echo"}}, CadenceMS: 100, FirstMedia: FirstMedia{TextContains: "echo"}, EchoTiming: true},
	}
	if err := w.Validate(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	platform, generator := Execute(ctx, w, token, nil)
	comparison := CompareDirectWebSocket(ctx, w, platform, generator)
	if comparison == nil || comparison.GeneratorBound || comparison.DeltaDistribution.Samples != len(added) {
		t.Fatalf("paired echo observations: %+v (platform generator: %+v)", comparison, generator)
	}
	for i, pair := range comparison.MatchedEchoDeltas {
		r := platform[i]
		if pair.Index != i || pair.DeltaMS < ms(added[i])-30 || pair.DeltaMS > ms(added[i])+50 ||
			r.Timing.WebSocketPeerRTTMS == nil || *r.Timing.WebSocketPeerRTTMS >= pair.PlatformMS ||
			r.FirstUsefulMS >= pair.PlatformMS-50 {
			t.Fatalf("sample %d did not separate the %s echo delay from peer RTT and decoy: %+v, %+v",
				i, added[i], pair, r.Timing)
		}
	}
	if comparison.DeltaDistribution.P95-comparison.DeltaDistribution.P50 < 60 {
		t.Fatalf("injected jitter disappeared: %+v", comparison.DeltaDistribution)
	}
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() == "semaphore_gateway_upstream_upgrade_seconds" {
			h := family.GetMetric()[0].GetHistogram()
			if h.GetSampleCount() != uint64(len(added)) || h.GetSampleSum() < (handshakeDelay*time.Duration(len(added))).Seconds() {
				t.Fatalf("upstream handshake delay missing: %v", h)
			}
			return
		}
	}
	t.Fatal("missing gateway upstream handshake metric")
}
