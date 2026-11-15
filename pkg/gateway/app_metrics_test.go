package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// refusingAuthority refuses every admission with err.
type refusingAuthority struct{ err error }

func (a refusingAuthority) Acquire(context.Context, string, string) (appcontrol.Lease, error) {
	return appcontrol.Lease{}, a.err
}
func (refusingAuthority) Connected(context.Context, appcontrol.Lease) error { return nil }
func (refusingAuthority) Release(context.Context, appcontrol.Lease, string, bool) error {
	return nil
}

func meteredProxy(t *testing.T, authority AppAuthority) (*AppMetrics, *prometheus.Registry, string) {
	t.Helper()
	reg := prometheus.NewRegistry()
	m, err := NewAppMetrics(reg)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := NewAppProxy(AppProxyConfig{Authority: authority, Metrics: m, Policies: []AppPolicy{{TenantID: "tenant", Token: strings.Repeat("s", 32), Apps: []string{"echo"}}}, MaxMessageBytes: 4 << 20})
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
	return m, reg, "ws" + strings.TrimPrefix(server.URL, "http") + "/v1/apps/echo/sessions"
}

func histogram(t *testing.T, reg *prometheus.Registry, name string) (count uint64, sum float64) {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
		for _, metric := range family.GetMetric() {
			h := metric.GetHistogram()
			count += h.GetSampleCount()
			sum += h.GetSampleSum()
		}
	}
	return count, sum
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestAppProxyMetersAdmissionAndModelAgnosticTimings(t *testing.T) {
	backend := appBackend(t)
	a := &testAppAuthority{endpoint: backend.URL, idle: 5 * time.Second, max: 10 * time.Second}
	m, reg, url := meteredProxy(t, a)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer " + strings.Repeat("s", 32)}}, Subprotocols: []string{"opaque"}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.CloseNow() }()
	if got := testutil.ToFloat64(m.live); got != 1 {
		t.Fatalf("live sessions while connected = %v", got)
	}
	for i := 0; i < 2; i++ {
		if i == 1 {
			time.Sleep(60 * time.Millisecond)
		}
		if err := c.Write(ctx, websocket.MessageBinary, []byte{1, 2, 3}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := c.Read(ctx); err != nil {
			t.Fatal(err)
		}
	}
	_ = c.Close(websocket.StatusNormalClosure, "done")
	if reason := waitAppRelease(t, a); reason != "closed" {
		t.Fatal(reason)
	}
	waitFor(t, "session end metrics", func() bool { return testutil.ToFloat64(m.ended.WithLabelValues("closed")) == 1 })

	if got := testutil.ToFloat64(m.admissions.WithLabelValues("websocket", "admitted")); got != 1 {
		t.Fatalf("admitted = %v", got)
	}
	if got := testutil.ToFloat64(m.live); got != 0 {
		t.Fatalf("live sessions after release = %v", got)
	}
	if n, _ := histogram(t, reg, "semaphore_gateway_admission_seconds"); n != 1 {
		t.Fatalf("admission observations = %d", n)
	}
	if n, _ := histogram(t, reg, "semaphore_gateway_first_app_message_seconds"); n != 1 {
		t.Fatalf("first app message observations = %d", n)
	}
	if n, sum := histogram(t, reg, "semaphore_gateway_first_response_seconds"); n != 1 || sum <= 0 || sum > 1 {
		t.Fatalf("first response: n=%d sum=%v", n, sum)
	}
	// Two echoes about 60 ms apart: the longest gap between app messages covers the sleep.
	if n, sum := histogram(t, reg, "semaphore_gateway_max_app_gap_seconds"); n != 1 || sum < 0.05 || sum > 2 {
		t.Fatalf("max app gap: n=%d sum=%v", n, sum)
	}
	if n, _ := histogram(t, reg, "semaphore_gateway_session_duration_seconds"); n != 1 {
		t.Fatalf("duration observations = %d", n)
	}
}

func TestAppProxyMetersRefusalsBySafeCode(t *testing.T) {
	for _, tc := range []struct {
		err     error
		outcome string
		status  int
	}{
		{appcontrol.ErrQueueFull, "queue_full", http.StatusTooManyRequests},
		{appcontrol.ErrSessionQuota, "session_quota", http.StatusTooManyRequests},
		{appcontrol.ErrCapacity, "capacity", http.StatusServiceUnavailable},
		{appcontrol.ErrUnknownApp, "unknown_app", http.StatusNotFound},
		{appcontrol.ErrAppPaused, "paused", http.StatusServiceUnavailable},
		{appcontrol.ErrWrongTransport, "wrong_transport", http.StatusConflict},
		{errors.New("tenant 42 database detail"), "unavailable", http.StatusServiceUnavailable},
	} {
		m, reg, url := meteredProxy(t, refusingAuthority{err: tc.err})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer " + strings.Repeat("s", 32)}}})
		cancel()
		if err == nil || resp == nil || resp.StatusCode != tc.status {
			t.Fatalf("%s: dial err=%v resp=%v", tc.outcome, err, resp)
		}
		if got := testutil.ToFloat64(m.admissions.WithLabelValues("websocket", tc.outcome)); got != 1 {
			t.Fatalf("%s counted %v", tc.outcome, got)
		}
		if n, _ := histogram(t, reg, "semaphore_gateway_admission_seconds"); n != 1 {
			t.Fatalf("%s: admission observations = %d", tc.outcome, n)
		}
		if got := testutil.ToFloat64(m.live); got != 0 {
			t.Fatalf("%s: live = %v", tc.outcome, got)
		}
	}
}

func TestAppProxyMetersUnauthenticatedRequestsAndSetupFailures(t *testing.T) {
	a := &testAppAuthority{endpoint: "http://127.0.0.1:1", idle: time.Second, max: time.Second}
	m, _, url := meteredProxy(t, a)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer " + strings.Repeat("x", 32)}}}); err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong key: %v", err)
	}
	if got := testutil.ToFloat64(m.admissions.WithLabelValues("websocket", "unauthorized")); got != 1 {
		t.Fatalf("unauthorized counted %v", got)
	}
	// Admitted, but nothing listens upstream: one dial failure, released, nothing live.
	if _, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer " + strings.Repeat("s", 32)}}}); err == nil || resp == nil || resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("unreachable upstream: %v", err)
	}
	waitAppRelease(t, a)
	if got := testutil.ToFloat64(m.setupFailures.WithLabelValues("dial")); got != 1 {
		t.Fatalf("dial failures = %v", got)
	}
	if got := testutil.ToFloat64(m.admissions.WithLabelValues("websocket", "admitted")); got != 1 {
		t.Fatalf("admitted = %v", got)
	}
	if got := testutil.ToFloat64(m.live); got != 0 {
		t.Fatalf("live = %v", got)
	}
}

func TestAppMetricsLabelsStayBounded(t *testing.T) {
	for reason, want := range map[string]string{
		"closed": "closed", "idle_timeout": "idle_timeout", "replica_lost": "replica_lost",
		"authority_lost": "authority_lost", "tenant-7 custom": "other", "": "other",
	} {
		if got := endReasonLabel(reason); got != want {
			t.Fatalf("endReasonLabel(%q) = %q, want %q", reason, got, want)
		}
	}
	if got := admissionOutcome(context.DeadlineExceeded); got != "timeout" {
		t.Fatalf("deadline outcome = %q", got)
	}
	var nilMetrics *AppMetrics
	nilMetrics.admitted("websocket", nil, time.Now()) // a proxy without metrics must not panic
	nilMetrics.sessionEnded("closed", nil)
}

// queuedAuthority holds every admission until released, like a queue wait.
type queuedAuthority struct {
	refusingAuthority
	entered, release chan struct{}
}

func (a queuedAuthority) Acquire(ctx context.Context, tenant, app string) (appcontrol.Lease, error) {
	a.entered <- struct{}{}
	select {
	case <-a.release:
	case <-ctx.Done():
	}
	return appcontrol.Lease{}, appcontrol.ErrCapacity
}

func TestAppProxyGaugesAdmissionsInProgress(t *testing.T) {
	a := queuedAuthority{refusingAuthority: refusingAuthority{err: appcontrol.ErrCapacity}, entered: make(chan struct{}, 1), release: make(chan struct{})}
	m, _, url := meteredProxy(t, a)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _, _ = websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer " + strings.Repeat("s", 32)}}})
	}()
	<-a.entered
	if got := testutil.ToFloat64(m.admitting); got != 1 {
		t.Fatalf("admissions in progress while waiting = %v", got)
	}
	close(a.release)
	<-done
	waitFor(t, "admission to finish", func() bool { return testutil.ToFloat64(m.admitting) == 0 })
	if got := testutil.ToFloat64(m.admissions.WithLabelValues("websocket", "capacity")); got != 1 {
		t.Fatalf("capacity refusal counted %v", got)
	}
}
