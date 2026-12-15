package gateway

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/ingress"
)

// timedAppProxy is testAppProxy with metrics and, optionally, Server-Timing answers.
func timedAppProxy(t *testing.T, a *testAppAuthority, serverTiming bool) (*httptest.Server, *prometheus.Registry) {
	t.Helper()
	reg := prometheus.NewRegistry()
	metrics, err := NewAppMetrics(reg)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := NewAppProxy(AppProxyConfig{
		Authority:       a,
		Policies:        []AppPolicy{{TenantID: "tenant", Token: strings.Repeat("s", 32), Apps: []string{"echo"}}},
		MaxMessageBytes: 4 << 20,
		Metrics:         metrics,
		ServerTiming:    serverTiming,
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(proxy)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := proxy.Close(ctx); err != nil {
			t.Error(err)
		}
		server.Close()
	})
	return server, reg
}

// serverTimingStages parses a Server-Timing value into stage → milliseconds.
func serverTimingStages(t *testing.T, value string) map[string]float64 {
	t.Helper()
	out := map[string]float64{}
	for _, entry := range strings.Split(value, ",") {
		name, dur, ok := strings.Cut(strings.TrimSpace(entry), ";dur=")
		if !ok {
			t.Fatalf("malformed Server-Timing entry %q in %q", entry, value)
		}
		name, ok = strings.CutPrefix(name, ServerTimingPrefix)
		if !ok {
			t.Fatalf("gateway entry %q is not in the platform namespace", entry)
		}
		ms, err := strconv.ParseFloat(dur, 64)
		if err != nil || ms < 0 {
			t.Fatalf("bad duration in %q", entry)
		}
		out[name] = ms
	}
	return out
}

func requireStages(t *testing.T, stages map[string]float64, want ...string) {
	t.Helper()
	for _, stage := range want {
		if _, ok := stages[stage]; !ok {
			t.Fatalf("stage %q missing from %v", stage, stages)
		}
	}
}

func TestAppStreamAnswersItsSetupStagesWhenConfigured(t *testing.T) {
	const appDelay = 15 * time.Millisecond
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(appDelay)
		w.Header().Set("Server-Timing", "app;dur=1, sema-admission;dur=0")
		// A direct (non-ingress) app cannot pose as the worker ingress.
		w.Header().Set(ingress.CheckTimeHeader, "999")
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(backend.Close)
	a := &testAppAuthority{endpoint: backend.URL, idle: 5 * time.Second, max: 30 * time.Second}
	server, reg := timedAppProxy(t, a, true)
	response, body := streamRequest(t, server, http.MethodPost, "/v1/apps/echo/stream/x", strings.Repeat("s", 32), "{}")
	if response.StatusCode != http.StatusOK || body != "ok" {
		t.Fatalf("stream: %d %q", response.StatusCode, body)
	}
	values := response.Header.Values("Server-Timing")
	if len(values) != 2 || values[0] != "app;dur=1" {
		t.Fatalf("want the app's own entry kept, its forged platform entry dropped and the gateway's added, got %q", values)
	}
	stages := serverTimingStages(t, values[1])
	requireStages(t, stages, setupAdmission, setupConnect, setupUpstream, setupTotal)
	if _, ok := stages[setupTLS]; ok {
		t.Fatalf("a plaintext upstream reported a TLS stage: %v", stages)
	}
	if _, ok := stages[setupIngressCheck]; ok {
		t.Fatalf("a direct app's header was taken as the ingress check: %v", stages)
	}
	if stages[setupUpstream] < float64(appDelay.Milliseconds()) || stages[setupTotal] < stages[setupUpstream] {
		t.Fatalf("upstream %.3f ms must cover the app's %v and fit inside total %.3f ms", stages[setupUpstream], appDelay, stages[setupTotal])
	}
	if response.Header.Get(ingress.CheckTimeHeader) != "" {
		t.Fatal("a platform header reached the client")
	}
	if n := testutil.CollectAndCount(reg, "semaphore_gateway_session_setup_seconds"); n < 4 {
		t.Fatalf("setup stage series: %d, want at least 4", n)
	}
	if got := testutil.ToFloat64(mustCounter(t, reg, transportHTTPStream, "new")); got != 1 {
		t.Fatalf("new upstream connections: %v, want 1", got)
	}
	waitAppRelease(t, a)
}

func TestAppSessionAnswersItsSetupStagesWhenConfigured(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"opaque"}})
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		<-r.Context().Done()
	}))
	t.Cleanup(backend.Close)
	a := &testAppAuthority{endpoint: backend.URL, idle: 5 * time.Second, max: 30 * time.Second}
	server, _ := timedAppProxy(t, a, true)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, response, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/apps/echo/sessions",
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + strings.Repeat("s", 32)}}, Subprotocols: []string{"opaque"}})
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close(websocket.StatusNormalClosure, "")
	stages := serverTimingStages(t, response.Header.Get("Server-Timing"))
	requireStages(t, stages, setupAdmission, setupConnect, setupUpstream, setupTotal)
	waitAppRelease(t, a)
}

func TestSetupStagesAreNotAnsweredByDefault(t *testing.T) {
	backend, _ := streamBackend(t, http.StatusOK, nil, []string{"ok"}, 0, false)
	a := &testAppAuthority{endpoint: backend.URL, idle: 5 * time.Second, max: 30 * time.Second}
	server, reg := timedAppProxy(t, a, false)
	response, _ := streamRequest(t, server, http.MethodPost, "/v1/apps/echo/stream/x", strings.Repeat("s", 32), "{}")
	if got := response.Header.Get("Server-Timing"); got != "" {
		t.Fatalf("Server-Timing answered without the option: %q", got)
	}
	// The metrics are recorded either way.
	if n := testutil.CollectAndCount(reg, "semaphore_gateway_session_setup_seconds"); n == 0 {
		t.Fatal("setup stages not recorded in metrics")
	}
	waitAppRelease(t, a)
}

func TestSessionSetupRendersStagesInOrderAndToleratesNil(t *testing.T) {
	var none *sessionSetup
	none.record(setupAdmission, time.Millisecond)
	none.upstreamAnswered(http.Header{}, true)
	if none.serverTiming() != "" || none.trace() != nil {
		t.Fatal("a nil setup must record and render nothing")
	}
	s := newSessionSetup(time.Now())
	s.record(setupTotal, 9*time.Millisecond)
	s.record(setupAdmission, 1500*time.Microsecond)
	s.record(setupFence, -time.Millisecond) // negative durations are dropped
	s.upstreamAnswered(http.Header{ingress.CheckTimeHeader: {"12000"}}, true)
	got := s.serverTiming()
	if !strings.HasPrefix(got, "sema-admission;dur=1.500, sema-ingress_check;dur=12.000, sema-total;dur=") || strings.Contains(got, "fence") {
		t.Fatalf("Server-Timing: %q", got)
	}
}

func mustCounter(t *testing.T, reg *prometheus.Registry, transport, connection string) prometheus.Collector {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() != "semaphore_gateway_upstream_connections_total" {
			continue
		}
		for _, m := range f.GetMetric() {
			labels := map[string]string{}
			for _, l := range m.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			if labels["transport"] == transport && labels["connection"] == connection {
				c := prometheus.NewCounter(prometheus.CounterOpts{Name: "copy"})
				c.Add(m.GetCounter().GetValue())
				return c
			}
		}
	}
	t.Fatalf("no upstream connection series for %s/%s", transport, connection)
	return nil
}

func TestWithoutPlatformServerTimingKeepsOnlyTheAppsOwnEntries(t *testing.T) {
	got := withoutPlatformServerTiming([]string{"db;dur=2, SEMA-total;dur=1", "sema-x", "cache;desc=hit"})
	if len(got) != 2 || got[0] != "db;dur=2" || got[1] != "cache;desc=hit" {
		t.Fatalf("got %q", got)
	}
	if withoutPlatformServerTiming([]string{"sema-a;dur=1"}) != nil {
		t.Fatal("an all-platform value must leave nothing")
	}
}

// A reroute reports only the attempt that answered (review finding 1).
func TestSessionSetupResetDropsTheFailedAttemptsConnectionStages(t *testing.T) {
	s := newSessionSetup(time.Now())
	s.record(setupAdmission, time.Millisecond)
	trace := s.trace()
	trace.ConnectStart("tcp", "a")
	trace.ConnectDone("tcp", "a", nil)
	trace.TLSHandshakeStart()
	trace.TLSHandshakeDone(tls.ConnectionState{}, nil)
	trace.GotConn(httptrace.GotConnInfo{})
	s.record(setupFence, time.Millisecond)
	s.resetAttempt()
	trace.GotConn(httptrace.GotConnInfo{Reused: true})
	stages, reused, gotConn := s.snapshot()
	if !reused || !gotConn {
		t.Fatal("the answering attempt's reused connection was not recorded")
	}
	for _, stage := range []string{setupConnect, setupTLS, setupFence} {
		if _, ok := stages[stage]; ok {
			t.Fatalf("stale %s from the failed attempt: %v", stage, stages)
		}
	}
	if _, ok := stages[setupAdmission]; !ok {
		t.Fatal("admission must survive a reroute")
	}
}

func TestWithoutPlatformServerTimingRespectsQuotedCommas(t *testing.T) {
	untouched := `db;desc="a, b";dur=3, cache;dur=1`
	if got := withoutPlatformServerTiming([]string{untouched}); len(got) != 1 || got[0] != untouched {
		t.Fatalf("a value with no platform entry must pass byte for byte: %q", got)
	}
	got := withoutPlatformServerTiming([]string{`db;desc="x, \"sema-y\"";dur=3, sema-total;dur=1`})
	if len(got) != 1 || got[0] != `db;desc="x, \"sema-y\"";dur=3` {
		t.Fatalf("got %q", got)
	}
}

func TestAdmissionAttemptStagesRequireAuthorityMeasurements(t *testing.T) {
	setup := newSessionSetup(time.Now())
	setup.recordAdmissionTrace(nil)
	if value := setup.serverTiming(); value != "" {
		t.Fatal("invented attempt measurement", value)
	}
	ctx, trace := appcontrol.WithAdmissionTrace(t.Context())
	stop := appcontrol.BeginAdmissionAttempt(ctx)
	stop()
	setup.recordAdmissionTrace(trace)
	requireStages(t, serverTimingStages(t, setup.serverTiming()), "admission_db", "admission_attempt_max")
}
