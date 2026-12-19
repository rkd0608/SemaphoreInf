package spike

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/agent/snapshot"
)

// fakeDriver emulates a workload. Each instance has its own marker set; a "leaky" driver
// shares markers between instances, as a reused writable layer would.
type fakeDriver struct {
	mu            sync.Mutex
	clock         *fakeClock
	coldStart     time.Duration
	restoreTimes  []time.Duration // per restore, cycled
	restoreErrAt  map[int]error
	wrongOutputAt map[int]bool
	procs         int
	restoreProcs  map[int]int
	leaky         bool // restored instances see earlier markers
	leakySource   bool // the snapshot source sees the reference's marker
	gpuLeakAt     map[int]bool
	checkpointErr error
	freshErr      error

	restores  int
	markers   map[string]map[string]bool
	shared    map[string]bool
	stopped   []string
	running   map[string]int // id -> restore index (0 for fresh)
	gpuLoaded bool
	drops     int
}

func newFakeDriver(clock *fakeClock) *fakeDriver {
	return &fakeDriver{
		clock: clock, coldStart: 300 * time.Second, restoreTimes: []time.Duration{4 * time.Second},
		procs: 2, markers: map[string]map[string]bool{}, shared: map[string]bool{}, running: map[string]int{},
	}
}

func (f *fakeDriver) FreshStart(_ context.Context, id string) (Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.freshErr != nil {
		return Instance{}, f.freshErr
	}
	f.clock.advance(f.coldStart)
	f.markers[id] = map[string]bool{}
	f.running[id] = 0
	return Instance{ID: id, BaseURL: "http://127.0.0.1:8000"}, nil
}

func (f *fakeDriver) Checkpoint(_ context.Context, inst Instance) (snapshot.Manifest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.checkpointErr != nil {
		return snapshot.Manifest{}, f.checkpointErr
	}
	f.clock.advance(40 * time.Second)
	delete(f.running, inst.ID)
	return snapshot.Manifest{Key: strings.Repeat("a", 64), TotalBytes: 8 << 30, Processes: f.procs}, nil
}

func (f *fakeDriver) Restore(_ context.Context, id string) (Instance, snapshot.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restores++
	n := f.restores
	f.clock.advance(f.restoreTimes[(n-1)%len(f.restoreTimes)])
	if err := f.restoreErrAt[n]; err != nil {
		return Instance{}, snapshot.Result{}, err
	}
	f.markers[id] = map[string]bool{}
	f.running[id] = n
	return Instance{ID: id}, snapshot.Result{Mode: snapshot.ModeRestore, Phases: map[string]float64{"criu_restore": 2}}, nil
}

func (f *fakeDriver) Generate(_ context.Context, inst Instance, p Prompt) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.wrongOutputAt[f.running[inst.ID]] && p.Temperature > 0 {
		return "drifted", nil
	}
	return fmt.Sprintf("out(%s,%d)", p.Text, p.Seed), nil
}

func (f *fakeDriver) Processes(_ context.Context, inst Instance) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n, ok := f.restoreProcs[f.running[inst.ID]]; ok {
		return n, nil
	}
	return f.procs, nil
}

func (f *fakeDriver) WriteMarker(_ context.Context, inst Instance, m string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.markers[inst.ID][m] = true
	f.shared[m] = true
	return nil
}

func (f *fakeDriver) HasMarker(_ context.Context, inst Instance, m string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if (f.leaky && f.running[inst.ID] > 0) || (f.leakySource && inst.ID == "snap-src") {
		return f.shared[m], nil
	}
	return f.markers[inst.ID][m], nil
}

func (f *fakeDriver) Stop(_ context.Context, inst Instance) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gpuLoaded = f.gpuLeakAt[f.running[inst.ID]]
	f.stopped = append(f.stopped, inst.ID)
	delete(f.running, inst.ID)
	return nil
}

func (f *fakeDriver) GPUMemoryUsedMiB(context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gpuLoaded {
		return 60000, nil
	}
	return 500, nil
}

func (f *fakeDriver) DropCaches(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.drops++
	return nil
}

func (f *fakeDriver) ReadRate(context.Context, snapshot.Manifest) (float64, error) {
	return 2e9, nil
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newClock() *fakeClock { return &fakeClock{t: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)} }

func TestRunGo(t *testing.T) {
	clock := newClock()
	d := newFakeDriver(clock)
	d.restoreTimes = []time.Duration{3 * time.Second, 4 * time.Second, 5 * time.Second}
	rep := Run(context.Background(), d, DefaultConfig(), clock.now)
	if rep.Verdict != VerdictGo || len(rep.Failed) != 0 || rep.Error != "" {
		t.Fatalf("verdict %s failed %v error %q notes %v", rep.Verdict, rep.Failed, rep.Error, rep.Notes)
	}
	if rep.Succeeded != 30 || len(rep.Attempts) != 30 || d.drops != 30 {
		t.Errorf("succeeded %d attempts %d drops %d", rep.Succeeded, len(rep.Attempts), d.drops)
	}
	if rep.ColdStartSeconds != 300 || rep.CheckpointSeconds != 40 || rep.SnapshotBytes != 8<<30 || rep.ReadBytesPerSec != 2e9 {
		t.Errorf("cold %v checkpoint %v bytes %d rate %v", rep.ColdStartSeconds, rep.CheckpointSeconds, rep.SnapshotBytes, rep.ReadBytesPerSec)
	}
	if rep.P50Seconds != 4 || rep.P95Seconds != 5 || rep.MaxSeconds != 5 {
		t.Errorf("p50 %v p95 %v max %v", rep.P50Seconds, rep.P95Seconds, rep.MaxSeconds)
	}
	if len(rep.ReferenceOutputs) != 2 || !slices.Contains(d.stopped, "fresh-ref") || !slices.Contains(d.stopped, "snap-src") || !slices.Contains(d.stopped, "restore-30") {
		t.Errorf("outputs %v stopped %v", rep.ReferenceOutputs, d.stopped)
	}
	if rep.Attempts[0].Phases["criu_restore"] != 2 {
		t.Errorf("phases not carried: %+v", rep.Attempts[0])
	}
}

func TestRunNoGoCriteria(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*fakeDriver)
		want  string
	}{
		{"restore failure", func(d *fakeDriver) {
			d.restoreErrAt = map[int]error{7: &snapshot.FallbackError{Reason: snapshot.ReasonRestore, Err: errors.New("criu: mount mismatch")}}
		}, "restore_success"},
		{"seeded drift", func(d *fakeDriver) { d.wrongOutputAt = map[int]bool{3: true} }, "output_equality"},
		{"leak", func(d *fakeDriver) { d.leaky = true }, "clean_isolation"},
		{"lost engine core", func(d *fakeDriver) { d.restoreProcs = map[int]int{5: 1} }, "multi_process"},
		{"gpu not released", func(d *fakeDriver) { d.gpuLeakAt = map[int]bool{2: true} }, "gpu_released"},
		{"slow", func(d *fakeDriver) { d.restoreTimes = []time.Duration{20 * time.Second} }, "p95_restore_time"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			clock := newClock()
			d := newFakeDriver(clock)
			c.setup(d)
			rep := Run(context.Background(), d, DefaultConfig(), clock.now)
			if rep.Verdict != VerdictNoGo || !slices.Contains(rep.Failed, c.want) {
				t.Fatalf("verdict %s failed %v, want %s", rep.Verdict, rep.Failed, c.want)
			}
		})
	}
	clock := newClock()
	d := newFakeDriver(clock)
	d.restoreErrAt = map[int]error{7: &snapshot.FallbackError{Reason: snapshot.ReasonGPURestore}}
	rep := Run(context.Background(), d, DefaultConfig(), clock.now)
	if rep.Attempts[6].Reason != snapshot.ReasonGPURestore || rep.Attempts[6].OK {
		t.Errorf("fallback reason not recorded: %+v", rep.Attempts[6])
	}
}

func TestRunIncompleteAndNotes(t *testing.T) {
	clock := newClock()
	d := newFakeDriver(clock)
	d.procs = 1
	d.restoreTimes = []time.Duration{12 * time.Second}
	cfg := DefaultConfig()
	cfg.Restores = 3
	rep := Run(context.Background(), d, cfg, clock.now)
	if rep.Verdict != VerdictIncomplete {
		t.Fatalf("verdict %s failed %v", rep.Verdict, rep.Failed)
	}
	notes := strings.Join(rep.Notes, "\n")
	if !strings.Contains(notes, "p50 12.00 s misses") || !strings.Contains(notes, "single CUDA process") {
		t.Errorf("notes %q", notes)
	}
}

func TestRunSetupFailures(t *testing.T) {
	clock := newClock()
	d := newFakeDriver(clock)
	d.freshErr = errors.New("image pull failed")
	if rep := Run(context.Background(), d, DefaultConfig(), clock.now); rep.Verdict != VerdictNoGo || !strings.Contains(rep.Error, "reference start") {
		t.Errorf("fresh failure: %s %q", rep.Verdict, rep.Error)
	}
	d = newFakeDriver(clock)
	d.checkpointErr = errors.New("criu dump: unreachable sharing")
	if rep := Run(context.Background(), d, DefaultConfig(), clock.now); rep.Verdict != VerdictNoGo || !strings.Contains(rep.Error, "checkpoint") {
		t.Errorf("checkpoint failure: %s %q", rep.Verdict, rep.Error)
	}
	d = newFakeDriver(clock)
	d.leakySource = true
	if rep := Run(context.Background(), d, DefaultConfig(), clock.now); rep.Verdict != VerdictNoGo || !strings.Contains(rep.Error, "snapshot source sees") {
		t.Errorf("source leak: %s %q", rep.Verdict, rep.Error)
	}
	bad := DefaultConfig()
	bad.Prompts = nil
	if rep := Run(context.Background(), newFakeDriver(clock), bad, clock.now); rep.Verdict != VerdictNoGo {
		t.Errorf("config without prompts: %s", rep.Verdict)
	}
}

func TestRunStopsOnCancel(t *testing.T) {
	clock := newClock()
	d := newFakeDriver(clock)
	ctx, cancel := context.WithCancel(context.Background())
	d.restoreErrAt = map[int]error{}
	hook := &cancelDriver{fakeDriver: d, cancelAt: 4, cancel: cancel}
	rep := Run(ctx, hook, DefaultConfig(), clock.now)
	if len(rep.Attempts) >= 30 || rep.Verdict != VerdictNoGo || !strings.Contains(strings.Join(rep.Notes, " "), "stopped early") {
		t.Errorf("attempts %d verdict %s notes %v", len(rep.Attempts), rep.Verdict, rep.Notes)
	}
}

type cancelDriver struct {
	*fakeDriver
	cancelAt int
	cancel   func()
}

func (c *cancelDriver) Restore(ctx context.Context, id string) (Instance, snapshot.Result, error) {
	inst, res, err := c.fakeDriver.Restore(ctx, id)
	if c.restores == c.cancelAt {
		c.cancel()
	}
	return inst, res, err
}

func TestPercentile(t *testing.T) {
	vals := []float64{9, 1, 2, 3, 4, 5, 6, 7, 8, 10}
	for p, want := range map[float64]float64{50: 5, 95: 10, 90: 9, 0: 1, 100: 10} {
		if got := Percentile(vals, p); got != want {
			t.Errorf("p%v = %v, want %v", p, got, want)
		}
	}
	if Percentile(nil, 50) != 0 {
		t.Error("empty percentile")
	}
	if !slices.Equal(vals, []float64{9, 1, 2, 3, 4, 5, 6, 7, 8, 10}) {
		t.Error("percentile sorted its input in place")
	}
}

// checkingDriver adds the option E profile check to the fake driver.
type checkingDriver struct {
	*fakeDriver
	violateAt map[string][]string
	errAt     map[string]error
	checked   []string
}

func (c *checkingDriver) CheckProfile(_ context.Context, inst Instance) ([]string, error) {
	c.checked = append(c.checked, inst.ID)
	return c.violateAt[inst.ID], c.errAt[inst.ID]
}

func TestRunChecksHardenedProfile(t *testing.T) {
	clock := newClock()
	d := &checkingDriver{fakeDriver: newFakeDriver(clock)}
	rep := Run(context.Background(), d, DefaultConfig(), clock.now)
	if rep.Verdict != VerdictGo || !rep.Hardened || rep.Runtime != "runc" || len(d.checked) != 31 {
		t.Fatalf("verdict %s hardened %v runtime %q checked %d failed %v", rep.Verdict, rep.Hardened, rep.Runtime, len(d.checked), rep.Failed)
	}

	clock = newClock()
	d = &checkingDriver{fakeDriver: newFakeDriver(clock), violateAt: map[string][]string{"restore-07": {"pid 4: uid 0"}}}
	rep = Run(context.Background(), d, DefaultConfig(), clock.now)
	if rep.Verdict != VerdictNoGo || !slices.Contains(rep.Failed, "hardened_profile") || len(rep.Attempts[6].ProfileViolations) != 1 {
		t.Errorf("restore violation: %s %v %+v", rep.Verdict, rep.Failed, rep.Attempts[6])
	}

	clock = newClock()
	d = &checkingDriver{fakeDriver: newFakeDriver(clock), violateAt: map[string][]string{"fresh-ref": {"root is writable"}}}
	rep = Run(context.Background(), d, DefaultConfig(), clock.now)
	if !slices.Contains(rep.Failed, "hardened_profile") || len(rep.ReferenceProfile) != 1 {
		t.Errorf("reference violation: %v %v", rep.Failed, rep.ReferenceProfile)
	}

	clock = newClock()
	d = &checkingDriver{fakeDriver: newFakeDriver(clock), errAt: map[string]error{"restore-02": errors.New("ps failed")}}
	rep = Run(context.Background(), d, DefaultConfig(), clock.now)
	if rep.Attempts[1].OK || !strings.Contains(rep.Attempts[1].Error, "profile check") || !slices.Contains(rep.Failed, "restore_success") {
		t.Errorf("check error: %+v %v", rep.Attempts[1], rep.Failed)
	}

	clock = newClock()
	d = &checkingDriver{fakeDriver: newFakeDriver(clock), errAt: map[string]error{"fresh-ref": errors.New("no proc")}}
	rep = Run(context.Background(), d, DefaultConfig(), clock.now)
	if rep.Verdict != VerdictNoGo || !strings.Contains(rep.Error, "reference profile check") {
		t.Errorf("reference check error: %s %q", rep.Verdict, rep.Error)
	}
}
