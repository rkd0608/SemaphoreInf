// Package metrics serves a process's Prometheus metrics on a separate private listener
// (ADR-066). Every process builds its own registry; nothing uses the library's global one.
package metrics

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Path is the only route the metrics listener serves.
const Path = "/metrics"

// NewRegistry returns a fresh registry with the Go runtime and process collectors, which the
// soak tests read for memory, goroutine and file-descriptor growth.
func NewRegistry() *prometheus.Registry {
	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	return reg
}

// ValidateListen accepts only a loopback or private IP literal with a numeric port. Metrics
// are operator data and never share, or sit beside, a public listener.
func ValidateListen(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("metrics listen %q: %w", addr, err)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("metrics listen %q: host must be an IP literal", addr)
	}
	if !ip.IsLoopback() && !ip.IsPrivate() {
		return fmt.Errorf("metrics listen %q: address must be loopback or private", addr)
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || port != strconv.FormatUint(n, 10) {
		return fmt.Errorf("metrics listen %q: numeric port required", addr)
	}
	return nil
}

// Listen validates addr and opens its listener.
func Listen(addr string) (net.Listener, error) {
	if err := ValidateListen(addr); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("metrics listen: %w", err)
	}
	return ln, nil
}

// Handler serves GET /metrics from reg and nothing else.
func Handler(reg *prometheus.Registry) http.Handler {
	exposition := promhttp.HandlerFor(reg, promhttp.HandlerOpts{ErrorHandling: promhttp.HTTPErrorOnError})
	mux := http.NewServeMux()
	mux.HandleFunc(Path, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		exposition.ServeHTTP(w, r)
	})
	return mux
}

// Serve serves reg on ln until ctx ends, then shuts down within five seconds.
func Serve(ctx context.Context, ln net.Listener, reg *prometheus.Registry) error {
	server := &http.Server{Handler: Handler(reg), ReadHeaderTimeout: 5 * time.Second}
	served := make(chan error, 1)
	go func() { served <- server.Serve(ln) }()
	select {
	case <-ctx.Done():
		shutdown, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		if err := server.Shutdown(shutdown); err != nil {
			return fmt.Errorf("metrics shutdown: %w", err)
		}
		return nil
	case err := <-served:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("metrics server: %w", err)
	}
}
