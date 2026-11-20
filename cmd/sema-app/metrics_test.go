package main

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/metrics"
)

// A bad metrics address, or metrics on a one-shot command, is refused before the process
// touches the directory (no DSN is set here).
func TestDurableMetricsListenIsRefusedFirst(t *testing.T) {
	t.Setenv("SEMA_APP_DSN", "")
	for _, tc := range []struct {
		command string
		args    []string
	}{
		{"durable-gateway", []string{"--id", "gw", "--metrics-listen", "0.0.0.0:9100"}},
		{"controller", []string{"--id", "c", "--metrics-listen", "8.8.8.8:9100"}},
		{"api", []string{"--metrics-listen", "localhost:9100"}},
		{"migrate", []string{"--metrics-listen", "127.0.0.1:0"}},
	} {
		err := runDurable(tc.command, tc.args)
		if err == nil || !strings.Contains(err.Error(), "metrics") {
			t.Fatalf("%s %v: %v", tc.command, tc.args, err)
		}
	}
}

func TestServeProcessMetricsServesUntilStopped(t *testing.T) {
	addr, stop, err := serveProcessMetrics("", metrics.NewRegistry())
	if err != nil || addr != "" || stop() != nil {
		t.Fatalf("empty address must leave metrics off: %q %v", addr, err)
	}
	addr, stop, err = serveProcessMetrics("127.0.0.1:0", metrics.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get("http://" + addr + metrics.Path)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "go_goroutines") {
		t.Fatalf("metrics: %d", resp.StatusCode)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if resp, err := http.Get("http://" + addr + metrics.Path); err == nil {
		_ = resp.Body.Close()
		t.Fatal("metrics still served after stop")
	}
}

// The prepared worker refuses a public metrics address before it contacts the control plane.
func TestPreparedWorkerRefusesPublicMetricsAddress(t *testing.T) {
	t.Setenv("SEMA_API_URL", "https://127.0.0.1:1")
	t.Setenv("SEMA_WORKER_ARTIFACT_TOKEN", "")
	err := runPreparedWorker([]string{
		"--allocation", "alloc-1", "--artifact-root", t.TempDir(), "--base-port", "18080",
		"--ingress-port", "18443", "--metrics-listen", "203.0.113.9:9102",
	})
	if err == nil || !strings.Contains(err.Error(), "metrics") {
		t.Fatalf("public metrics address: %v", err)
	}
}
