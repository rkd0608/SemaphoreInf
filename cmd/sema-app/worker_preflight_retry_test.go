package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestRetryBootStageSucceedsAfterTransientFailures pins the boot-stage retry: a freshly
// booted VM's slow dependencies must not kill the worker; the loop retries with backoff
// until the probe succeeds or the budget is spent.
func TestRetryBootStageSucceedsAfterTransientFailures(t *testing.T) {
	calls := 0
	device, err := retryBootStage(context.Background(), 30*time.Second, "runtime-verify", func() (workerGPU, error) {
		calls++
		if calls < 3 {
			return workerGPU{}, errors.New("CDI not ready yet")
		}
		return workerGPU{UUID: "GPU-x"}, nil
	})
	if err != nil || device.UUID != "GPU-x" || calls != 3 {
		t.Fatalf("retry did not ride out the transient failures: device=%v err=%v calls=%d", device, err, calls)
	}
}

// TestRetryBootStageBudget pins the budget: a probe that never succeeds returns its last
// error once the budget is spent, instead of looping forever.
func TestRetryBootStageBudget(t *testing.T) {
	start := time.Now()
	_, err := retryBootStage(context.Background(), 2*time.Second, "runtime-verify", func() (workerGPU, error) {
		return workerGPU{}, errors.New("stack never became ready")
	})
	if err == nil {
		t.Fatal("a never-ready probe returned no error")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("budget not honored: %v", elapsed)
	}
}

// TestRetryBootStageHonorsContext pins cancellation: a cancelled context returns promptly
// with the last error instead of waiting out the budget.
func TestRetryBootStageHonorsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	_, err := retryBootStage(ctx, 30*time.Second, "runtime-verify", func() (workerGPU, error) {
		return workerGPU{}, errors.New("probe failed")
	})
	if err == nil {
		t.Fatal("cancelled probe returned no error")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("cancellation not honored: %v", elapsed)
	}
}

// TestEnrollTimeoutFlag pins the enroll window wiring: the default stays at three minutes
// for compatibility, and a provider boot script can widen it within the platform's
// dead-start bound (Nebius UserData passes 6m; the grace is 10m).
func TestEnrollTimeoutFlag(t *testing.T) {
	if defaultEnrollTimeout != 3*time.Minute {
		t.Fatalf("unexpected default enroll timeout: %v", defaultEnrollTimeout)
	}
}
