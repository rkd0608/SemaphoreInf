package metrics

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

func TestListenAcceptsOnlyLoopbackOrPrivateIPWithPort(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:0", "[::1]:0"} {
		ln, err := Listen(addr)
		if err != nil {
			t.Fatalf("%s refused: %v", addr, err)
		}
		_ = ln.Close()
	}
	for _, addr := range []string{"10.0.0.5:9100", "192.168.1.7:9100", "172.16.0.1:9100", "[fd00::1]:9100"} {
		if err := ValidateListen(addr); err != nil {
			t.Fatalf("%s refused: %v", addr, err)
		}
	}
	for _, addr := range []string{"", ":9100", "0.0.0.0:9100", "[::]:9100", "8.8.8.8:9100", "localhost:9100", "10.0.0.5", "10.0.0.5:", "10.0.0.5:http"} {
		if err := ValidateListen(addr); err == nil {
			t.Fatalf("%q accepted", addr)
		}
		if ln, err := Listen(addr); err == nil {
			_ = ln.Close()
			t.Fatalf("Listen(%q) accepted", addr)
		}
	}
}

func scrape(t *testing.T, url, method string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func TestServeExposesTheRegistryAndRuntimeOnlyOnGetMetrics(t *testing.T) {
	reg := NewRegistry()
	probe := prometheus.NewCounter(prometheus.CounterOpts{Name: "semaphore_test_probe_total", Help: "test"})
	reg.MustRegister(probe)
	probe.Add(3)
	ln, err := Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- Serve(ctx, ln, reg) }()
	base := "http://" + ln.Addr().String()

	status, body := scrape(t, base+"/metrics", http.MethodGet)
	if status != http.StatusOK || !strings.Contains(body, "semaphore_test_probe_total 3") || !strings.Contains(body, "go_goroutines") {
		t.Fatalf("metrics: %d %q", status, body)
	}
	if status, _ := scrape(t, base+"/metrics", http.MethodPost); status != http.StatusMethodNotAllowed {
		t.Fatalf("POST answered %d", status)
	}
	if status, _ := scrape(t, base+"/", http.MethodGet); status != http.StatusNotFound {
		t.Fatalf("other path answered %d", status)
	}
	cancel()
	select {
	case err := <-served:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not stop with its context")
	}
}

func TestRegistriesAreIndependent(t *testing.T) {
	a, b := NewRegistry(), NewRegistry()
	c := prometheus.NewCounter(prometheus.CounterOpts{Name: "semaphore_test_shared_total", Help: "test"})
	a.MustRegister(c)
	if err := b.Register(c); err != nil {
		t.Fatalf("second registry refused an independent registration: %v", err)
	}
	if err := prometheus.DefaultRegisterer.Register(prometheus.NewCounter(prometheus.CounterOpts{Name: "semaphore_test_shared_total", Help: "test"})); err != nil {
		t.Fatalf("NewRegistry touched the global default registry: %v", err)
	}
}
