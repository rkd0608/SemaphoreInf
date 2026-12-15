package appcontrol

import (
	"context"
	"sync"
	"time"
)

// AdmissionTrace measures directory attempts within one session admission. Capacity sleeps
// and the gateway's concurrency queue are outside these attempts. No payload/identity is kept.
// Only benchmark requests opt in; an authority that does not instrument attempts stays absent.
type AdmissionTrace struct {
	mu            sync.Mutex
	attempts      int
	total, max    time.Duration
	parts         [3]time.Duration
	partsRecorded bool
}
type admissionTraceKey struct{}

func WithAdmissionTrace(ctx context.Context) (context.Context, *AdmissionTrace) {
	trace := &AdmissionTrace{}
	return context.WithValue(ctx, admissionTraceKey{}, trace), trace
}
func BeginAdmissionAttempt(ctx context.Context) func() {
	trace, _ := ctx.Value(admissionTraceKey{}).(*AdmissionTrace)
	if trace == nil {
		return nil
	}
	start := time.Now()
	return func() {
		d := time.Since(start)
		trace.mu.Lock()
		defer trace.mu.Unlock()
		trace.attempts++
		trace.total += d
		trace.max = max(trace.max, d)
	}
}
func (t *AdmissionTrace) Snapshot() (attempts int, total, maximum time.Duration) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.attempts, t.total, t.max
}

// RecordAdmissionFunctionStages retains bounded SQL substage timings on benchmark requests.
func RecordAdmissionFunctionStages(ctx context.Context, prefix, pick, writes time.Duration) {
	trace, _ := ctx.Value(admissionTraceKey{}).(*AdmissionTrace)
	if trace == nil {
		return
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.partsRecorded = true
	for i, d := range []time.Duration{prefix, pick, writes} {
		trace.parts[i] += d
	}
}
func (t *AdmissionTrace) FunctionStages() map[string]time.Duration {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.partsRecorded {
		return nil
	}
	return map[string]time.Duration{"admission_prefix": t.parts[0], "admission_pick": t.parts[1], "admission_writes": t.parts[2]}
}
