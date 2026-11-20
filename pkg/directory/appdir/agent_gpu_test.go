package appdir

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"
)

type gpuDirFake struct {
	mu    sync.Mutex
	puts  int
	off   bool
	fail  error
	calls chan struct{}
}

func (d *gpuDirFake) PutGPUSample(_ context.Context, _ Member, gpus []GPUReading) (GPUSampleResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.puts++
	select {
	case d.calls <- struct{}{}:
	default:
	}
	return GPUSampleResult{Off: d.off}, d.fail
}

func waitCalls(t *testing.T, ch chan struct{}, n int) {
	t.Helper()
	for range n {
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Fatal("sampler did not report")
		}
	}
}

func TestGPULoopReportsEveryTickAndBacksOffWhenOff(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	d := &gpuDirFake{calls: make(chan struct{}, 8)}
	sample := func(context.Context) ([]GPUReading, error) { return []GPUReading{h100(10, 10)}, nil }
	timing := gpuTiming{every: 10 * time.Millisecond, offPause: time.Hour}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runGPUSampler(ctx, d, Member{ID: "w"}, sample, timing, slog.New(slog.DiscardHandler))
	}()
	waitCalls(t, d.calls, 3)
	d.mu.Lock()
	d.off = true
	d.mu.Unlock()
	waitCalls(t, d.calls, 1) // the first answer that says off
	time.Sleep(50 * time.Millisecond)
	d.mu.Lock()
	after := d.puts
	d.mu.Unlock()
	time.Sleep(50 * time.Millisecond)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.puts != after {
		t.Fatalf("kept reporting while off: %d then %d", after, d.puts)
	}
	cancel()
	<-done
}

func TestGPULoopStopsWhenTheHostHasNoGPU(t *testing.T) {
	d := &gpuDirFake{calls: make(chan struct{}, 8)}
	calls := 0
	sample := func(context.Context) ([]GPUReading, error) { calls++; return nil, ErrNoGPUs }
	done := make(chan struct{})
	go func() {
		defer close(done)
		runGPUSampler(t.Context(), d, Member{ID: "w"}, sample, gpuTiming{every: time.Millisecond, offPause: time.Hour}, slog.New(slog.DiscardHandler))
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a host without GPUs kept sampling")
	}
	if calls != 1 || d.puts != 0 {
		t.Fatalf("samples %d puts %d", calls, d.puts)
	}
}

func TestGPULoopKeepsGoingAfterAFailedReport(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	d := &gpuDirFake{calls: make(chan struct{}, 8), fail: errors.New("network")}
	sample := func(context.Context) ([]GPUReading, error) { return []GPUReading{h100(10, 10)}, nil }
	done := make(chan struct{})
	go func() {
		defer close(done)
		runGPUSampler(ctx, d, Member{ID: "w"}, sample, gpuTiming{every: 5 * time.Millisecond, offPause: time.Hour}, slog.New(slog.DiscardHandler))
	}()
	waitCalls(t, d.calls, 3)
	cancel()
	<-done
}
