package appcontrol

import (
	"context"
	"testing"
	"time"
)

func TestAdmissionTraceExcludesWaitingOutsideAttempts(t *testing.T) {
	if BeginAdmissionAttempt(context.Background()) != nil {
		t.Fatal("uninstrumented request allocated a timer")
	}
	ctx, trace := WithAdmissionTrace(t.Context())
	attempts, total, maximum := trace.Snapshot()
	if attempts != 0 || total != 0 || maximum != 0 {
		t.Fatal("empty trace invented a measurement")
	}
	start := time.Now()
	stop := BeginAdmissionAttempt(ctx)
	time.Sleep(5 * time.Millisecond)
	stop()
	time.Sleep(60 * time.Millisecond) // representative capacity wait, not a DB attempt
	stop = BeginAdmissionAttempt(ctx)
	time.Sleep(5 * time.Millisecond)
	stop()
	attempts, total, maximum = trace.Snapshot()
	if attempts != 2 || total < 10*time.Millisecond || maximum > total || time.Since(start)-total < 60*time.Millisecond {
		t.Fatal("capacity wait included in DB attempts", attempts, total, maximum)
	}
}
