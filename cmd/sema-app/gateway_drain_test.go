package main

import (
	"context"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/gateway"
)

// drainProbe records the stop order a planned gateway restart must follow (ADR-094).
type drainProbe struct {
	mu       sync.Mutex
	events   []string
	draining bool
	release  chan struct{}
}

func (p *drainProbe) note(event string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, event)
}

func (p *drainProbe) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	p.mu.Lock()
	draining := p.draining
	p.mu.Unlock()
	if draining {
		p.note("refused")
		http.Error(w, "gateway draining", http.StatusServiceUnavailable)
		return
	}
	p.note("served")
	w.WriteHeader(http.StatusNoContent)
}

func (p *drainProbe) Drain() {
	p.mu.Lock()
	p.draining = true
	p.mu.Unlock()
	p.note("drain")
}

func (p *drainProbe) Idle(ctx context.Context) error {
	p.note("idle-wait")
	select {
	case <-p.release:
		return nil
	case <-ctx.Done():
		p.note("drain-timeout")
		return ctx.Err()
	}
}

func freeListen(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

func get(t *testing.T, url string) int {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		return -1
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestServeDrainingFailsReadinessThenServesThenDrains(t *testing.T) {
	listen := freeListen(t)
	probe := &drainProbe{release: make(chan struct{})}
	readiness := gateway.NewReadiness(nil)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serveDraining(ctx, listen, probe, readiness, drainBounds{readinessWait: 600 * time.Millisecond, drain: 5 * time.Second}, "test gateway")
	}()
	base := "http://" + listen
	deadline := time.Now().Add(3 * time.Second)
	for get(t, base+gateway.ReadinessPath) != http.StatusOK {
		if time.Now().After(deadline) {
			t.Fatal("gateway never became ready")
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop() // SIGTERM
	time.Sleep(100 * time.Millisecond)
	if code := get(t, base+gateway.ReadinessPath); code != http.StatusServiceUnavailable {
		t.Fatalf("readiness after the signal: %d", code)
	}
	// Within the readiness wait the gateway still serves sessions.
	if code := get(t, base+"/v1/apps/echo/sessions"); code != http.StatusNoContent {
		t.Fatalf("request during the readiness wait: %d", code)
	}
	time.Sleep(700 * time.Millisecond)
	// Draining: refused, while the drain waits for live sessions.
	if code := get(t, base+"/v1/apps/echo/sessions"); code != http.StatusServiceUnavailable {
		t.Fatalf("request while draining: %d", code)
	}
	select {
	case err := <-done:
		t.Fatalf("stopped before the live sessions ended: %v", err)
	default:
	}
	close(probe.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not stop after the drain")
	}
	if code := get(t, base+gateway.ReadinessPath); code != -1 {
		t.Fatalf("listener still open: %d", code)
	}
	probe.mu.Lock()
	defer probe.mu.Unlock()
	want := []string{"served", "drain", "idle-wait", "refused"}
	if len(probe.events) != len(want) {
		t.Fatalf("events %v, want %v", probe.events, want)
	}
	for i := range want {
		if probe.events[i] != want[i] {
			t.Fatalf("events %v, want %v", probe.events, want)
		}
	}
}

func TestServeDrainingWithoutBoundsStopsAtOnce(t *testing.T) {
	probe := &drainProbe{release: make(chan struct{})}
	ctx, stop := context.WithCancel(context.Background())
	stop()
	started := time.Now()
	if err := serveDraining(ctx, freeListen(t), probe, gateway.NewReadiness(nil), drainBounds{}, "test gateway"); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("zero bounds took %v", elapsed)
	}
	if (drainBounds{readinessWait: -time.Second}).validate() == nil || (drainBounds{drain: time.Hour}).validate() == nil {
		t.Fatal("invalid drain bounds accepted")
	}
}
