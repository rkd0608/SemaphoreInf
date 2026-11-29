package agent

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/runnerlink"
)

// placeholderMesh stands for another session's live process; Stop only checks it is held.
func placeholderMesh() *runnerlink.ProcessMesh { return &runnerlink.ProcessMesh{} }

// gpuState is a fake device: memory rises while the engine runs and falls when it exits.
type gpuState struct {
	mu      sync.Mutex
	used    map[string]int
	stuck   bool // memory never returns, e.g. another process still holds the device
	samples int
}

func (g *gpuState) sample(_ context.Context, gpus []string) (map[string]int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.samples++
	out := map[string]int{}
	for _, id := range gpus {
		out[id] = g.used[id]
	}
	return out, nil
}

func (g *gpuState) set(value int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for id := range g.used {
		if g.stuck && value < g.used[id] {
			continue
		}
		g.used[id] = value
	}
}

func testLaunch() EngineLaunch {
	return EngineLaunch{
		Argv:                 []string{"sleep", "60"},
		HealthURL:            "http://127.0.0.1:8099/health",
		GPUs:                 []string{"0", "1"},
		StartupTimeoutS:      5,
		BaselineToleranceMiB: 512,
		BaselineWaitS:        2,
		ReleaseMode:          "process_restart",
	}
}

func testSupervisor(t *testing.T, gpu *gpuState, healthy func(context.Context, string) error) *EngineSupervisor {
	t.Helper()
	s := &EngineSupervisor{Launch: testLaunch(), Sample: gpu.sample, Poll: 10 * time.Millisecond}
	s.Healthy = func(ctx context.Context, url string) error {
		if err := healthy(ctx, url); err != nil {
			return err
		}
		gpu.set(60000) // weights loaded
		return nil
	}
	s.afterStop = func() { gpu.set(4) }
	return s
}

func okHealth(context.Context, string) error { return nil }

func TestEngineLaunchValidation(t *testing.T) {
	cases := map[string]func(*EngineLaunch){
		"argv":          func(l *EngineLaunch) { l.Argv = nil },
		"loopback":      func(l *EngineLaunch) { l.HealthURL = "http://10.0.0.5:8099/health" },
		"gpus":          func(l *EngineLaunch) { l.GPUs = nil },
		"mode":          func(l *EngineLaunch) { l.ReleaseMode = "native_verified" },
		"timeout":       func(l *EngineLaunch) { l.StartupTimeoutS = 0 },
		"secret":        func(l *EngineLaunch) { l.Env = []string{"HF_TOKEN=abc"} },
		"cpu with gpus": func(l *EngineLaunch) { l.CPUOnly = true },
	}
	for name, mutate := range cases {
		launch := testLaunch()
		mutate(&launch)
		if err := launch.Validate(); err == nil {
			t.Fatalf("%s: invalid launch plan accepted", name)
		}
	}
	if err := testLaunch().Validate(); err != nil {
		t.Fatal(err)
	}
	cpu := testLaunch()
	cpu.GPUs, cpu.CPUOnly = nil, true
	if err := cpu.Validate(); err != nil {
		t.Fatalf("explicit CPU plan refused: %v", err)
	}
}

func TestSupervisorRefusesIncompleteIdleBaseline(t *testing.T) {
	s := &EngineSupervisor{Launch: testLaunch(), Sample: func(context.Context, []string) (map[string]int, error) { return map[string]int{"0": 4}, nil }}
	if err := s.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "incomplete idle baseline") {
		t.Fatalf("baseline accepted: %v", err)
	}
	if s.Running() {
		t.Fatal("process started without a complete idle baseline")
	}
}

func TestStartRecordsTheIdleBaselineBeforeTheFirstLaunch(t *testing.T) {
	gpu := &gpuState{used: map[string]int{"0": 4, "1": 4}}
	s := testSupervisor(t, gpu, okHealth)
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.baseline["0"] != 4 || s.baseline["1"] != 4 {
		t.Fatalf("baseline %v", s.baseline)
	}
	if err := s.Start(context.Background()); err == nil {
		t.Fatal("second start accepted while the engine runs")
	}
}

func TestRestartStopsWaitsForTheBaselineAndRelaunches(t *testing.T) {
	gpu := &gpuState{used: map[string]int{"0": 4, "1": 4}}
	s := testSupervisor(t, gpu, okHealth)
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	first := s.cmd.Process.Pid
	if err := s.Restart(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s.cmd.Process.Pid == first {
		t.Fatal("engine was not relaunched")
	}
	if s.Restarts() != 1 {
		t.Fatal("restart not counted")
	}
}

func TestRestartRefusesWhenTheGPUDoesNotReturnToBaseline(t *testing.T) {
	gpu := &gpuState{used: map[string]int{"0": 4, "1": 4}}
	s := testSupervisor(t, gpu, okHealth)
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	gpu.mu.Lock()
	gpu.stuck = true
	gpu.mu.Unlock()
	err := s.Restart(context.Background())
	if err == nil || !strings.Contains(err.Error(), "baseline") {
		t.Fatalf("restart released capacity without the device returning: %v", err)
	}
	if s.running() {
		t.Fatal("engine relaunched onto a device that still holds memory")
	}
}

func TestRestartRefusesWhenTheRelaunchNeverBecomesHealthy(t *testing.T) {
	gpu := &gpuState{used: map[string]int{"0": 4, "1": 4}}
	calls := 0
	s := testSupervisor(t, gpu, func(context.Context, string) error {
		calls++
		if calls > 1 {
			return errors.New("not ready")
		}
		return nil
	})
	s.Launch.StartupTimeoutS = 1
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Restart(context.Background()); err == nil {
		t.Fatal("unhealthy relaunch reported as released")
	}
	if s.running() {
		t.Fatal("unhealthy engine left running")
	}
}

func TestStopReleasesByRestartOnlyWhenTheEngineIsExclusive(t *testing.T) {
	gpu := &gpuState{used: map[string]int{"0": 4, "1": 4}}
	s := testSupervisor(t, gpu, okHealth)
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	spec := ProcessSpec{SessionID: "s", RunnerID: "r", ModelRevision: "pinned", LeaseEpoch: 1}
	other := ProcessSpec{SessionID: "other", RunnerID: "r", ModelRevision: "pinned", LeaseEpoch: 1}
	r := &PythonRuntime{
		RealEngine:     true,
		ModelRevision:  "pinned",
		RestartRelease: s,
		units:          map[string]pythonUnit{"s": {spec: spec}, "other": {spec: other, mesh: placeholderMesh()}},
	}
	if err := r.Stop(context.Background(), spec); err == nil || !strings.Contains(err.Error(), "another") {
		t.Fatalf("restart release ran while another session shares the engine: %v", err)
	}
	delete(r.units, "other")
	if err := r.Stop(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if s.Restarts() != 1 {
		t.Fatal("release did not restart the engine")
	}
	// Idempotent: a repeated stop does not restart again.
	if err := r.Stop(context.Background(), spec); err != nil || s.Restarts() != 1 {
		t.Fatalf("repeated stop restarted again: %v", err)
	}
	if err := r.EnsureReady(context.Background(), spec, directory.Epoch{SessionID: "x"}); err == nil {
		t.Fatal("stopped session became ready")
	}
}

func TestLoadEngineLaunchAcceptsThePackagePlanAndRefusesUnknownFields(t *testing.T) {
	dir := t.TempDir()
	good := dir + "/launch.json"
	plan := `{"argv":["vllm","serve","/m","--omni"],"env":["CUDA_VISIBLE_DEVICES=0,1"],` +
		`"health_url":"http://127.0.0.1:8099/health","gpus":["0","1"],"startup_timeout_s":900,` +
		`"baseline_tolerance_mib":512,"baseline_wait_s":60,"release_mode":"process_restart"}`
	if err := os.WriteFile(good, []byte(plan), 0o600); err != nil {
		t.Fatal(err)
	}
	launch, err := LoadEngineLaunch(good)
	if err != nil || len(launch.GPUs) != 2 {
		t.Fatalf("package plan refused: %v", err)
	}
	bad := dir + "/bad.json"
	if err := os.WriteFile(bad, []byte(strings.Replace(plan, `"gpus"`, `"surprise":1,"gpus"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadEngineLaunch(bad); err == nil {
		t.Fatal("unknown launch field accepted")
	}
}

func TestCancelledRestartCompletesStopAndCannotRelaunch(t *testing.T) {
	gpu := &gpuState{used: map[string]int{"0": 4, "1": 4}}
	supervisor := testSupervisor(t, gpu, okHealth)
	if err := supervisor.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer supervisor.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := supervisor.Restart(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled restart: %v", err)
	}
	if supervisor.cmd != nil || supervisor.pendingStop || supervisor.Restarts() != 0 {
		t.Fatal("cancelled restart abandoned stop or relaunched")
	}
	if err := supervisor.StopAndVerify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestRestartReportsItsStepsInOrder(t *testing.T) {
	gpu := &gpuState{used: map[string]int{"0": 4, "1": 4}}
	s := testSupervisor(t, gpu, okHealth)
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var steps []appcontrol.StartupPhase
	observe := func(_ context.Context, step appcontrol.StartupPhase) { steps = append(steps, step) }
	prepare := func(context.Context) error { return nil }
	if err := s.restart(context.Background(), prepare, observe); err != nil {
		t.Fatal(err)
	}
	want := []appcontrol.StartupPhase{appcontrol.RecycleStop, appcontrol.RecycleBaseline, appcontrol.RecycleReplace, appcontrol.StartupApplication}
	if !slices.Equal(steps, want) {
		t.Fatalf("restart steps = %v, want %v", steps, want)
	}
	// Without a preparation there is no replacement step.
	steps = nil
	if err := s.restart(context.Background(), nil, observe); err != nil {
		t.Fatal(err)
	}
	if want := []appcontrol.StartupPhase{appcontrol.RecycleStop, appcontrol.RecycleBaseline, appcontrol.StartupApplication}; !slices.Equal(steps, want) {
		t.Fatalf("restart steps without preparation = %v, want %v", steps, want)
	}
}

// M2: a worker that lists compute processes splits the baseline wait: device_baseline lasts
// until memory is back, device_processes until no compute process remains. It is reported
// once, even when processes linger for several passes.
func TestRestartReportsDeviceProcessesOnceWhenProcessesAreListed(t *testing.T) {
	gpu := &gpuState{used: map[string]int{"0": 4, "1": 4}}
	s := testSupervisor(t, gpu, okHealth)
	lists := 0
	s.Processes = func(context.Context, []string) (map[string]int, error) {
		lists++
		if lists%3 != 0 { // two passes with a lingering process per wait
			return map[string]int{"0": 1, "1": 0}, nil
		}
		return map[string]int{"0": 0, "1": 0}, nil
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var steps []appcontrol.StartupPhase
	observe := func(_ context.Context, step appcontrol.StartupPhase) { steps = append(steps, step) }
	if err := s.restart(context.Background(), nil, observe); err != nil {
		t.Fatal(err)
	}
	want := []appcontrol.StartupPhase{appcontrol.RecycleStop, appcontrol.RecycleBaseline, appcontrol.RecycleProcesses, appcontrol.StartupApplication}
	if !slices.Equal(steps, want) {
		t.Fatalf("restart steps = %v, want %v", steps, want)
	}
	if w := s.LastBaselineWait(); w == nil || w.ProcessPasses != 2 {
		t.Fatalf("baseline wait = %+v, want 2 process passes", w)
	}
}
