package agent

import (
	"context"
	"strings"
	"testing"
	"time"
)

// Plan 24 B1: production replicas never set BaselineToleranceMiB, so it is 0 MiB. A few MiB
// of driver memory left after the engine exits then make every recycle wait the whole
// BaselineWaitS and fail. This pins today's behavior; plan 24 B2 sets a measured tolerance.
func TestZeroToleranceTurnsDriverResidueIntoAFullBaselineWaitAndAFailedRecycle(t *testing.T) {
	const residueMiB = 2
	for _, tc := range []struct {
		name        string
		toleranceMi int
		wantErr     bool
	}{
		{"zero tolerance (today's replica default)", 0, true},
		{"a tolerance above the residue", 64, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gpu := &gpuState{used: map[string]int{"0": 4, "1": 4}}
			s := testSupervisor(t, gpu, okHealth)
			s.Launch.BaselineToleranceMiB = tc.toleranceMi
			s.Launch.BaselineWaitS = 1
			s.afterStop = func() { gpu.set(4 + residueMiB) }
			if err := s.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			began := time.Now()
			err := s.Restart(context.Background())
			waited := time.Since(began)
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "baseline") {
					t.Fatalf("restart with %d MiB residue and zero tolerance: %v", residueMiB, err)
				}
				if waited < time.Second {
					t.Fatalf("refused after %v, before the %ds baseline wait ran out", waited, s.Launch.BaselineWaitS)
				}
				return
			}
			if err != nil {
				t.Fatalf("restart with residue inside tolerance: %v", err)
			}
			if waited >= time.Second {
				t.Fatalf("residue inside tolerance still waited %v", waited)
			}
		})
	}
}
