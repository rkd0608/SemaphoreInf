package main

import (
	"context"
	"log/slog"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/metrics"
)

// newAgentMetrics joins the agent metrics to reg; nil when metrics are off.
func newAgentMetrics(reg prometheus.Registerer) (*appdir.AgentMetrics, error) {
	if reg == nil {
		return nil, nil
	}
	return appdir.NewAgentMetrics(reg)
}

// serveProcessMetrics opens the metrics listener now, so a bad or busy address fails before
// the role starts, and serves reg until stop. An empty listen leaves metrics off (ADR-066).
func serveProcessMetrics(listen string, reg *prometheus.Registry) (addr string, stop func() error, err error) {
	if listen == "" {
		return "", func() error { return nil }, nil
	}
	ln, err := metrics.Listen(listen)
	if err != nil {
		return "", nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- metrics.Serve(ctx, ln, reg) }()
	addr = ln.Addr().String()
	slog.Info("metrics ready", "listen", addr)
	return addr, func() error {
		cancel()
		return <-served
	}, nil
}
