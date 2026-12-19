package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// EngineLaunch is the package-derived plan for one dedicated engine process (plan 10, M2).
// It is produced by `python -m semaphore_adapters.model_package launch-plan`; the agent never
// builds model-specific commands itself.
type EngineLaunch struct {
	Argv                 []string `json:"argv"`
	Env                  []string `json:"env"`
	HealthURL            string   `json:"health_url"`
	GPUs                 []string `json:"gpus"`
	StartupTimeoutS      int      `json:"startup_timeout_s"`
	BaselineToleranceMiB int      `json:"baseline_tolerance_mib"`
	BaselineWaitS        int      `json:"baseline_wait_s"`
	ReleaseMode          string   `json:"release_mode"`
	CPUOnly              bool     `json:"cpu_only,omitempty"`
}

var secretEnv = []string{"TOKEN", "SECRET", "PASSWORD", "API_KEY", "CREDENTIAL"}

// Validate refuses plans that could not be released honestly or would leak credentials.
func (l EngineLaunch) Validate() error {
	if len(l.Argv) == 0 || l.Argv[0] == "" {
		return errors.New("engine launch: argv required")
	}
	if l.ReleaseMode != "process_restart" {
		return errors.New("engine launch: only process_restart packages are supervised here")
	}
	if (len(l.GPUs) == 0) != l.CPUOnly {
		return errors.New("engine launch: owned gpus required unless explicitly cpu_only")
	}
	if l.StartupTimeoutS <= 0 || l.StartupTimeoutS > 3600 || l.BaselineToleranceMiB < 0 || l.BaselineWaitS < 0 {
		return errors.New("engine launch: invalid timeout or baseline bounds")
	}
	parsed, err := url.Parse(l.HealthURL)
	if err != nil || parsed.Scheme != "http" {
		return errors.New("engine launch: loopback http health url required")
	}
	if ip := net.ParseIP(parsed.Hostname()); ip == nil || !ip.IsLoopback() {
		return errors.New("engine launch: loopback http health url required")
	}
	for _, item := range l.Env {
		key, _, _ := strings.Cut(strings.ToUpper(item), "=")
		for _, word := range secretEnv {
			if strings.Contains(key, word) {
				return fmt.Errorf("engine launch: credential-like variable %q must come from the agent environment", key)
			}
		}
	}
	return nil
}

// LoadEngineLaunch reads and validates a bounded launch plan.
func LoadEngineLaunch(path string) (EngineLaunch, error) {
	var launch EngineLaunch
	data, err := os.ReadFile(path)
	if err != nil {
		return launch, fmt.Errorf("engine launch: read plan: %w", err)
	}
	if len(data) > 64*1024 {
		return launch, errors.New("engine launch: plan too large")
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&launch); err != nil {
		return launch, fmt.Errorf("engine launch: decode plan: %w", err)
	}
	return launch, launch.Validate()
}

// GPUSampler returns used device memory in MiB for each owned GPU.
type GPUSampler func(ctx context.Context, gpus []string) (map[string]int, error)

// ComputeProcessLister returns the number of compute processes on each owned GPU.
type ComputeProcessLister func(ctx context.Context, gpus []string) (map[string]int, error)

// EngineSupervisor owns one dedicated engine process group and releases a finished session by
// restarting it. Release is honest only because the engine serves one session at a time and
// the device must return to its recorded idle baseline before capacity is freed.
type EngineSupervisor struct {
	Launch EngineLaunch
	Sample GPUSampler
	// Processes, when set, must report zero compute processes on every owned GPU before the
	// device counts as released. Memory tolerance absorbs driver noise; this keeps the
	// guarantee that no process of ours is left on the device (plan 24 B2).
	Processes ComputeProcessLister
	Healthy   func(ctx context.Context, url string) error
	Poll      time.Duration
	// AfterStop confirms external runtime termination (for example a container).
	// A process exiting alone does not establish that its external workload stopped.
	AfterStop   func(context.Context) error
	Output      io.Writer
	Environment func() []string
	// Progress, when set with ProgressSilence, keeps a start alive while the app reports
	// progress, up to ProgressLimit, and fails it after ProgressSilence without any (ADR-153).
	Progress        *StartupProgress
	ProgressSilence time.Duration
	ProgressLimit   time.Duration
	// OnPhase receives each reported phase on the starting goroutine.
	OnPhase func(PhaseEvent)

	mu          sync.Mutex
	cmd         *exec.Cmd
	done        chan struct{}
	baseline    map[string]int
	residue     map[string]int // used minus baseline per GPU at the last accepted release
	lastWait    *BaselineWait  // how the last baseline wait went (M2: device_baseline timing)
	restarts    int
	afterStop   func() // test seam: the fake device releases memory when the process exits
	pendingStop bool
}

// Start records the idle baseline (first call only) and launches the engine.
func (s *EngineSupervisor) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.Launch.Validate(); err != nil {
		return err
	}
	if s.Sample == nil {
		return errors.New("engine supervisor: gpu sampler required")
	}
	if s.cmd != nil || s.pendingStop {
		return errors.New("engine supervisor: engine already running")
	}
	if s.baseline == nil {
		baseline, err := s.Sample(ctx, s.Launch.GPUs)
		if err != nil {
			return fmt.Errorf("engine supervisor: sample idle baseline: %w", err)
		}
		for _, gpu := range s.Launch.GPUs {
			if used, ok := baseline[gpu]; !ok || used < 0 {
				return errors.New("engine supervisor: incomplete idle baseline")
			}
		}
		s.baseline = baseline
	} else if err := s.awaitBaseline(ctx); err != nil {
		return err
	}
	return s.launch(ctx)
}

// Restart releases a finished session: stop the group, require the idle baseline, relaunch.
// Any failure leaves the engine stopped and returns an error, so capacity stays held.
func (s *EngineSupervisor) Restart(ctx context.Context) error {
	return s.restart(ctx, nil, nil)
}

// restart tells observe each step as it begins: stop, baseline, replacement (only with a
// preparation) and application startup.
func (s *EngineSupervisor) restart(ctx context.Context, prepare func(context.Context) error, observe appcontrol.RecycleObserver) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastWait, s.residue = nil, nil
	if s.cmd == nil {
		return errors.New("engine supervisor: engine not running")
	}
	if observe == nil {
		observe = func(context.Context, appcontrol.StartupPhase) {}
	}
	observe(ctx, appcontrol.RecycleStop)
	// Once termination starts, cancellation cannot abandon the owned process
	// halfway through teardown. It can still forbid baseline reuse/relaunch.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	err := s.stop(cleanup)
	cancel()
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	observe(ctx, appcontrol.RecycleBaseline)
	if err := s.awaitBaselineObserved(ctx, func() { observe(ctx, appcontrol.RecycleProcesses) }); err != nil {
		return err
	}
	if prepare != nil {
		observe(ctx, appcontrol.RecycleReplace)
		if err := prepare(ctx); err != nil {
			return err
		}
	}
	observe(ctx, appcontrol.StartupApplication)
	if err := s.launch(ctx); err != nil {
		return err
	}
	s.restarts++
	return nil
}

// Restarts reports completed restart releases.
func (s *EngineSupervisor) Restarts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.restarts
}

// Close stops the engine at agent shutdown.
func (s *EngineSupervisor) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cmd != nil || s.pendingStop {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = s.stop(ctx)
	}
}

func (s *EngineSupervisor) running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cmd == nil {
		return false
	}
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

// Running reports process liveness; health and admission are separate checks.
func (s *EngineSupervisor) Running() bool { return s.running() }

// StopAndVerify stops the runtime and verifies device release without relaunching.
func (s *EngineSupervisor) StopAndVerify(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cmd != nil || s.pendingStop {
		if err := s.stop(ctx); err != nil {
			return err
		}
	}
	if s.baseline == nil {
		return nil
	}
	return s.awaitBaseline(ctx)
}

func (s *EngineSupervisor) poll() time.Duration {
	if s.Poll > 0 {
		return s.Poll
	}
	return time.Second
}

func (s *EngineSupervisor) launch(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd := exec.Command(s.Launch.Argv[0], s.Launch.Argv[1:]...)
	env := os.Environ()
	if s.Environment != nil {
		env = s.Environment()
	}
	cmd.Env = append(env, s.Launch.Env...)
	cmd.Stdout, cmd.Stderr = s.Output, s.Output
	// A descendant that left the group could hold the output pipe open; never let it delay
	// the exit the supervisor waits for.
	cmd.WaitDelay = time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("engine supervisor: start engine: %w", err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	s.cmd, s.done = cmd, done
	healthy := s.Healthy
	if healthy == nil {
		healthy = httpHealthy
	}
	started := time.Now()
	budget := time.Duration(s.Launch.StartupTimeoutS) * time.Second
	if s.Progress != nil {
		s.Progress.Reset()
	}
	for {
		select {
		case <-done:
			s.drainPhases()
			cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			err := s.stop(cleanup)
			cancel()
			return errors.Join(appcontrol.ErrStartupProcessExited, err)
		default:
		}
		if healthy(ctx, s.Launch.HealthURL) == nil {
			s.drainPhases()
			return nil
		}
		s.drainPhases()
		if s.Progress.Expired(time.Now(), started, budget, s.ProgressLimit, s.ProgressSilence) || ctx.Err() != nil {
			_ = s.stop(context.Background())
			if errors.Is(ctx.Err(), context.Canceled) {
				return ctx.Err()
			}
			return appcontrol.ErrStartupHealthTimeout
		}
		time.Sleep(s.poll())
	}
}

// drainPhases hands reported phases to OnPhase on the starting goroutine, so a checkpoint
// never runs concurrently with the start that owns it.
func (s *EngineSupervisor) drainPhases() {
	if s.Progress == nil {
		return
	}
	for _, e := range s.Progress.Drain() {
		if s.OnPhase != nil {
			s.OnPhase(e)
		}
	}
}

// stop terminates the whole process group, escalating to SIGKILL, and confirms exit.
func (s *EngineSupervisor) stop(ctx context.Context) error {
	if s.cmd == nil {
		return s.finishStop(ctx)
	}
	cmd, done := s.cmd, s.done
	for _, step := range []struct {
		signal syscall.Signal
		wait   time.Duration
	}{{syscall.SIGTERM, 15 * time.Second}, {syscall.SIGKILL, 5 * time.Second}} {
		if err := syscall.Kill(-cmd.Process.Pid, step.signal); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("engine supervisor: signal engine group %d: %w", cmd.Process.Pid, err)
		}
		select {
		case <-done:
			// The leader may exit while descendants still run. Signal the whole group.
			if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				return fmt.Errorf("engine supervisor: kill remaining group: %w", err)
			}
			s.cmd, s.done = nil, nil
			s.pendingStop = true
			return s.finishStop(ctx)
		case <-time.After(step.wait):
		case <-ctx.Done():
			return fmt.Errorf("engine supervisor: stop engine: %w", ctx.Err())
		}
	}
	return errors.New("engine supervisor: engine group did not exit")
}

func (s *EngineSupervisor) finishStop(ctx context.Context) error {
	if !s.pendingStop {
		return nil
	}
	if s.AfterStop != nil {
		if err := s.AfterStop(ctx); err != nil {
			return fmt.Errorf("engine supervisor: runtime stop unconfirmed: %w", err)
		}
	}
	if s.afterStop != nil {
		s.afterStop()
	}
	s.pendingStop = false
	return nil
}

// BaselineWait is how one wait for the device's idle baseline went, so the recycle's
// device_baseline step can be split into sampling cost, memory release and process exit
// (Plan 26 M2: a ~4.5 s device_baseline on a CPU-light echo app was unexplained).
type BaselineWait = appcontrol.BaselineWait

func msSince(t time.Time) float64 { return float64(time.Since(t).Microseconds()) / 1000 }

func (s *EngineSupervisor) awaitBaseline(ctx context.Context) error {
	return s.awaitBaselineObserved(ctx, nil)
}

// awaitBaselineObserved also calls memoryBack once, on the first pass where device memory is
// at baseline, when compute processes are listed too; the wait then lasts until they are gone.
func (s *EngineSupervisor) awaitBaselineObserved(ctx context.Context, memoryBack func()) error {
	began := time.Now()
	wait := &BaselineWait{PollMs: float64(s.poll().Microseconds()) / 1000}
	defer func() {
		wait.TotalMs = msSince(began)
		s.lastWait = wait
	}()
	deadline := began.Add(time.Duration(s.Launch.BaselineWaitS) * time.Second)
	for {
		wait.Passes++
		sampled := time.Now()
		used, err := s.Sample(ctx, s.Launch.GPUs)
		wait.SampleMs += msSince(sampled)
		memoryOK := err == nil && s.atBaseline(used)
		var procs map[string]int
		var procErr error
		if memoryOK && s.Processes != nil {
			if memoryBack != nil {
				memoryBack()
				memoryBack = nil
			}
			listed := time.Now()
			procs, procErr = s.Processes(ctx, s.Launch.GPUs)
			wait.ProcessListMs += msSince(listed)
		}
		released := memoryOK && procErr == nil && noComputeProcesses(procs, s.Launch.GPUs, s.Processes != nil)
		switch {
		case !memoryOK:
			wait.MemoryPasses++
		case !released:
			wait.ProcessPasses++
		}
		if released {
			wait.Accepted = true
			s.residue = make(map[string]int, len(s.Launch.GPUs))
			for _, gpu := range s.Launch.GPUs {
				s.residue[gpu] = used[gpu] - s.baseline[gpu]
			}
			return nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			if memoryOK {
				return fmt.Errorf("engine supervisor: device not released: compute processes remain %v (list error: %v)", procs, procErr)
			}
			return fmt.Errorf("engine supervisor: device memory did not return to baseline %v + %d MiB (now %v, sample error: %v)", s.baseline, s.Launch.BaselineToleranceMiB, used, err)
		}
		time.Sleep(s.poll())
	}
}

func noComputeProcesses(procs map[string]int, gpus []string, required bool) bool {
	if !required {
		return true
	}
	for _, gpu := range gpus {
		if n, ok := procs[gpu]; !ok || n != 0 {
			return false
		}
	}
	return true
}

func (s *EngineSupervisor) atBaseline(used map[string]int) bool {
	for _, gpu := range s.Launch.GPUs {
		now, ok := used[gpu]
		baseline, known := s.baseline[gpu]
		if !ok || !known || now < 0 || now > baseline+s.Launch.BaselineToleranceMiB {
			return false
		}
	}
	return true
}

func httpHealthy(ctx context.Context, target string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New("engine not healthy: " + strconv.Itoa(resp.StatusCode))
	}
	return nil
}

// nvidiaSMITarget limits a query to the owned GPUs, so a faulted GPU elsewhere on the host (a
// lost GPU makes an unscoped query exit non-zero) cannot block reading the rest (Plan 38 M4).
func nvidiaSMITarget(gpus []string, args ...string) []string {
	if len(gpus) == 0 {
		return args
	}
	return append(args, "--id="+strings.Join(gpus, ","))
}

// NvidiaSMIComputeProcesses counts compute processes per owned GPU index or UUID.
func NvidiaSMIComputeProcesses(ctx context.Context, gpus []string) (map[string]int, error) {
	ids, err := exec.CommandContext(ctx, "nvidia-smi", nvidiaSMITarget(gpus, "--query-gpu=index,uuid", "--format=csv,noheader")...).Output()
	if err != nil {
		return nil, fmt.Errorf("nvidia-smi: %w", err)
	}
	apps, err := exec.CommandContext(ctx, "nvidia-smi", nvidiaSMITarget(gpus, "--query-compute-apps=gpu_uuid,pid", "--format=csv,noheader")...).Output()
	if err != nil {
		return nil, fmt.Errorf("nvidia-smi: %w", err)
	}
	return countComputeProcesses(string(ids), string(apps), gpus)
}

func countComputeProcesses(idsCSV, appsCSV string, gpus []string) (map[string]int, error) {
	uuidOf := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(idsCSV), "\n") {
		fields := strings.Split(line, ",")
		if len(fields) != 2 {
			continue
		}
		index, uuid := strings.TrimSpace(fields[0]), strings.TrimSpace(fields[1])
		uuidOf[index], uuidOf[uuid] = uuid, uuid
	}
	perUUID := map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(appsCSV), "\n") {
		fields := strings.Split(line, ",")
		if len(fields) != 2 {
			continue
		}
		perUUID[strings.TrimSpace(fields[0])]++
	}
	result := map[string]int{}
	for _, gpu := range gpus {
		uuid, ok := uuidOf[gpu]
		if !ok {
			return nil, fmt.Errorf("nvidia-smi: gpu %q not found", gpu)
		}
		result[gpu] = perUUID[uuid]
	}
	return result, nil
}

// NvidiaSMISampler reads used memory per GPU index or UUID from nvidia-smi.
func NvidiaSMISampler(ctx context.Context, gpus []string) (map[string]int, error) {
	out, err := exec.CommandContext(ctx, "nvidia-smi", nvidiaSMITarget(gpus, "--query-gpu=index,uuid,memory.used", "--format=csv,noheader,nounits")...).Output()
	if err != nil {
		return nil, fmt.Errorf("nvidia-smi: %w", err)
	}
	used := map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Split(line, ",")
		if len(fields) != 3 {
			continue
		}
		mib, err := strconv.Atoi(strings.TrimSpace(fields[2]))
		if err != nil {
			continue
		}
		used[strings.TrimSpace(fields[0])] = mib
		used[strings.TrimSpace(fields[1])] = mib
	}
	result := map[string]int{}
	for _, gpu := range gpus {
		value, ok := used[gpu]
		if !ok {
			return nil, fmt.Errorf("nvidia-smi: gpu %q not found", gpu)
		}
		result[gpu] = value
	}
	return result, nil
}

// LastResidue reports used minus baseline MiB per GPU at the last accepted release, so the
// tolerance can be sized from real samples. Nil before the first release.
func (s *EngineSupervisor) LastResidue() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.residue == nil {
		return nil
	}
	out := make(map[string]int, len(s.residue))
	for gpu, mib := range s.residue {
		out[gpu] = mib
	}
	return out
}

// LastBaselineWait reports how the last baseline wait went. Nil before the first wait.
func (s *EngineSupervisor) LastBaselineWait() *BaselineWait {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastWait == nil {
		return nil
	}
	out := *s.lastWait
	return &out
}

// Baseline returns a copy of the recorded idle device memory.
func (s *EngineSupervisor) Baseline() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]int, len(s.baseline))
	for gpu, mib := range s.baseline {
		out[gpu] = mib
	}
	return out
}
