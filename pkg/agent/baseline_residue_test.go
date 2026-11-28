package agent

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// Plan 24 B2: a few MiB of driver memory left after the engine exits is absorbed by the
// default tolerance instead of stalling the recycle for the whole BaselineWaitS. Residue above
// the tolerance (a leftover CUDA context) still fails, and is recorded when accepted.
func TestBaselineToleranceAbsorbsDriverResidueButNotALeftoverContext(t *testing.T) {
	for _, tc := range []struct {
		name       string
		residueMiB int
		wantErr    bool
	}{
		{"driver residue inside the default tolerance", 2, false},
		{"residue at the tolerance edge", DefaultBaselineToleranceMiB, false},
		{"a leftover CUDA context", 400, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gpu := &gpuState{used: map[string]int{"0": 4, "1": 4}}
			s := testSupervisor(t, gpu, okHealth)
			s.Launch.BaselineToleranceMiB = DefaultBaselineToleranceMiB
			s.Launch.BaselineWaitS = 1
			residue := tc.residueMiB
			s.afterStop = func() { gpu.set(4 + residue) }
			if err := s.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			began := time.Now()
			err := s.Restart(context.Background())
			waited := time.Since(began)
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "baseline") {
					t.Fatalf("restart with %d MiB residue: %v", residue, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("restart with residue inside tolerance: %v", err)
			}
			if waited >= time.Second {
				t.Fatalf("residue inside tolerance still waited %v", waited)
			}
			if got := s.LastResidue(); got["0"] != residue || got["1"] != residue {
				t.Fatalf("recorded residue %v, want %d MiB per GPU", got, residue)
			}
		})
	}
}

// A compute process left on an owned GPU blocks release even when memory is inside tolerance.
func TestLeftoverComputeProcessBlocksReleaseUntilItExits(t *testing.T) {
	gpu := &gpuState{used: map[string]int{"0": 4, "1": 4}}
	s := testSupervisor(t, gpu, okHealth)
	s.Launch.BaselineToleranceMiB = DefaultBaselineToleranceMiB
	s.Launch.BaselineWaitS = 1
	var mu sync.Mutex
	procs := 1
	s.Processes = func(context.Context, []string) (map[string]int, error) {
		mu.Lock()
		defer mu.Unlock()
		return map[string]int{"0": procs, "1": 0}, nil
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	err := s.Restart(context.Background())
	if err == nil || !strings.Contains(err.Error(), "compute processes remain") {
		t.Fatalf("restart with a leftover compute process: %v", err)
	}

	// Once the straggler exits, release succeeds without waiting out the deadline.
	mu.Lock()
	procs = 0
	mu.Unlock()
	if err := s.Start(context.Background()); err != nil {
		t.Fatalf("start after the process exited: %v", err)
	}
}

func TestGPUReplicaDefaultsToNonZeroToleranceAndProcessCheck(t *testing.T) {
	spec := gpuTestSpec(t)
	r, err := NewAppReplica(spec, AppReplicaOptions{HostPort: 8765, GPUs: []string{"0"}, BaselineWaitS: 60})
	if err != nil {
		t.Fatal(err)
	}
	if got := r.supervisor.Launch.BaselineToleranceMiB; got != DefaultBaselineToleranceMiB {
		t.Fatalf("GPU replica tolerance %d, want %d", got, DefaultBaselineToleranceMiB)
	}
	if r.supervisor.Processes == nil {
		t.Fatal("GPU replica has no compute-process check")
	}
	explicit, err := NewAppReplica(spec, AppReplicaOptions{HostPort: 8765, GPUs: []string{"0"}, BaselineToleranceMiB: 8})
	if err != nil {
		t.Fatal(err)
	}
	if got := explicit.supervisor.Launch.BaselineToleranceMiB; got != 8 {
		t.Fatalf("explicit tolerance %d, want 8", got)
	}
}

func TestCountComputeProcessesByIndexOrUUID(t *testing.T) {
	ids := "0, GPU-aaa\n1, GPU-bbb\n"
	apps := "GPU-aaa, 1234\nGPU-aaa, 1235\n"
	got, err := countComputeProcesses(ids, apps, []string{"0", "GPU-bbb"})
	if err != nil {
		t.Fatal(err)
	}
	if got["0"] != 2 || got["GPU-bbb"] != 0 {
		t.Fatalf("counts %v", got)
	}
	if got, err := countComputeProcesses(ids, "", []string{"1"}); err != nil || got["1"] != 0 {
		t.Fatalf("no processes: %v %v", got, err)
	}
	if _, err := countComputeProcesses(ids, apps, []string{"7"}); err == nil {
		t.Fatal("unknown GPU accepted")
	}
}

func gpuTestSpec(t *testing.T) appspec.Spec {
	t.Helper()
	// Loaded without echoSpec's source-drift check, which is unrelated to this test.
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec.GPU = appspec.GPU{Type: "customer-device", Count: 1}
	return spec
}
