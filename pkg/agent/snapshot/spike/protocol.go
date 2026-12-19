// Package spike runs ADR-127's go/no-go protocol for GPU snapshot restore on one host
// (ADR-153 track C1): a fresh reference start, one checkpoint of a second fresh start that has
// served nothing, then N restores into fresh containers. Each restore is timed to ready, must
// produce the reference's outputs under fixed seeds, must show no residue of earlier
// instances, must restore every process of the tree, and must release the GPU when stopped.
package spike

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/semaphoreinf/platform/pkg/agent/snapshot"
)

// Instance is one running container of the workload.
type Instance struct {
	ID      string `json:"id"`
	BaseURL string `json:"base_url"`
}

// Prompt is one fixed-seed request. Temperature 0 checks greedy equality; a positive
// temperature with a seed checks that sampler state is restored too.
type Prompt struct {
	Text        string  `json:"text"`
	MaxTokens   int     `json:"max_tokens"`
	Temperature float64 `json:"temperature"`
	Seed        int     `json:"seed"`
}

// Driver is the host-side workload control the protocol needs. The real driver uses runc,
// cuda-checkpoint and CRIU through package snapshot; tests use a fake.
type Driver interface {
	// FreshStart starts a container normally and returns once it answers the ready probe.
	FreshStart(ctx context.Context, id string) (Instance, error)
	// Checkpoint snapshots a ready instance that has served nothing; the instance stops.
	Checkpoint(ctx context.Context, inst Instance) (snapshot.Manifest, error)
	// Restore restores the snapshot into a fresh container and returns once it answers the
	// same ready probe a normal start must pass (ADR-127 decision 2).
	Restore(ctx context.Context, id string) (Instance, snapshot.Result, error)
	Generate(ctx context.Context, inst Instance, p Prompt) (string, error)
	// Processes counts the instance's processes that hold a CUDA context.
	Processes(ctx context.Context, inst Instance) (int, error)
	// WriteMarker leaves session residue (a file in the container's writable layer) in an
	// instance; HasMarker reports whether an instance can see an earlier marker.
	WriteMarker(ctx context.Context, inst Instance, marker string) error
	HasMarker(ctx context.Context, inst Instance, marker string) (bool, error)
	Stop(ctx context.Context, inst Instance) error
	// GPUMemoryUsedMiB reads the GPU's used memory with no instance running.
	GPUMemoryUsedMiB(ctx context.Context) (int64, error)
	// DropCaches empties the page cache so a restore reads the snapshot from disk.
	DropCaches(ctx context.Context) error
	// ReadRate reads every snapshot file once, uncached, and returns bytes per second.
	ReadRate(ctx context.Context, m snapshot.Manifest) (float64, error)
}

// ProfileChecker is implemented by a driver whose containers run under the option E hardened
// profile (package hardening). The protocol checks every fresh and restored instance against
// it; a violation fails the hardened_profile criterion.
type ProfileChecker interface {
	CheckProfile(ctx context.Context, inst Instance) ([]string, error)
}

// Config sets the protocol. Defaults are ADR-127's and ADR-153's numbers.
type Config struct {
	Restores    int           `json:"restores"`     // N; ADR-127 asks for 30
	MinRestores int           `json:"min_restores"` // a run with fewer is INCOMPLETE, never GO
	Prompts     []Prompt      `json:"prompts"`
	DropCaches  bool          `json:"drop_caches"`
	P95Limit    time.Duration `json:"p95_limit"`  // ADR-153 C1 exit: <= 15 s on one GPU
	P50Target   time.Duration `json:"p50_target"` // Plan 31 §3: vLLM-class recycle <= 10 s p50
	// GPUIdleMiB is the most memory a GPU may show used with no instance (driver overhead).
	GPUIdleMiB int64 `json:"gpu_idle_mib"`
}

// DefaultConfig is the ADR-127 protocol.
func DefaultConfig() Config {
	return Config{
		Restores: 30, MinRestores: 30, DropCaches: true,
		P95Limit: 15 * time.Second, P50Target: 10 * time.Second, GPUIdleMiB: 1024,
		Prompts: []Prompt{
			{Text: "The capital of France is", MaxTokens: 32, Temperature: 0, Seed: 0},
			{Text: "Write one sentence about the sea.", MaxTokens: 48, Temperature: 0.8, Seed: 1234},
		},
	}
}

func (c Config) validate() error {
	if c.Restores < 1 || c.MinRestores < 1 {
		return errors.New("spike: restores and min_restores must be at least 1")
	}
	if len(c.Prompts) == 0 {
		return errors.New("spike: at least one prompt is needed for output equality")
	}
	if c.P95Limit <= 0 || c.P50Target <= 0 {
		return errors.New("spike: p95 limit and p50 target must be positive")
	}
	return nil
}

// Attempt is one restore.
type Attempt struct {
	ID             string             `json:"id"`
	OK             bool               `json:"ok"`
	Seconds        float64            `json:"seconds"`
	Reason         string             `json:"reason,omitempty"`
	Error          string             `json:"error,omitempty"`
	OutputsMatch   bool               `json:"outputs_match"`
	Mismatches     []int              `json:"mismatched_prompts,omitempty"`
	Processes      int                `json:"processes"`
	MarkerLeak     bool               `json:"marker_leak"`
	GPUAfterStopMB int64              `json:"gpu_after_stop_mib"`
	Phases         map[string]float64 `json:"phases_s,omitempty"`
	// GenerateSeconds is the time the fixed prompts took, for per-runtime overhead.
	GenerateSeconds   float64  `json:"generate_s"`
	ProfileViolations []string `json:"profile_violations,omitempty"`
}

// Report is the spike's result and verdict.
type Report struct {
	Config           Config    `json:"config"`
	Runtime          string    `json:"runtime"` // runc or runsc, from the manifest
	Started          time.Time `json:"started"`
	Finished         time.Time `json:"finished"`
	ColdStartSeconds float64   `json:"cold_start_s"`
	ReferenceOutputs []string  `json:"reference_outputs"`
	// ReferenceGenerateSeconds is the fresh start's prompt time; with GenerateSeconds it gives
	// the serving overhead of the runtime (runc vs runsc) per engine.
	ReferenceGenerateSeconds float64            `json:"reference_generate_s"`
	ReferenceProfile         []string           `json:"reference_profile_violations,omitempty"`
	Hardened                 bool               `json:"hardened"`
	Processes                int                `json:"processes"`
	CheckpointSeconds        float64            `json:"checkpoint_s"`
	Manifest                 *snapshot.Manifest `json:"manifest,omitempty"`
	SnapshotBytes            int64              `json:"snapshot_bytes"`
	ReadBytesPerSec          float64            `json:"read_bytes_per_s"`
	Attempts                 []Attempt          `json:"attempts"`
	Succeeded                int                `json:"succeeded"`
	P50Seconds               float64            `json:"restore_p50_s"`
	P95Seconds               float64            `json:"restore_p95_s"`
	MaxSeconds               float64            `json:"restore_max_s"`
	Verdict                  string             `json:"verdict"` // GO, NO-GO or INCOMPLETE
	Failed                   []string           `json:"failed_criteria,omitempty"`
	Notes                    []string           `json:"notes,omitempty"`
	Error                    string             `json:"error,omitempty"`
}

// Verdicts.
const (
	VerdictGo         = "GO"
	VerdictNoGo       = "NO-GO"
	VerdictIncomplete = "INCOMPLETE"
)

// Run executes the protocol. A setup failure (reference start, checkpoint) ends the run with
// NO-GO and the error; a failed restore is recorded and the run continues.
func Run(ctx context.Context, d Driver, cfg Config, now func() time.Time) Report {
	if now == nil {
		now = time.Now
	}
	rep := Report{Config: cfg, Started: now().UTC()}
	finish := func(err error) Report {
		if err != nil {
			rep.Error = err.Error()
			rep.Verdict = VerdictNoGo
			rep.Failed = append(rep.Failed, "setup")
		}
		rep.Finished = now().UTC()
		return rep
	}
	if err := cfg.validate(); err != nil {
		return finish(err)
	}
	if err := reference(ctx, d, cfg, now, &rep); err != nil {
		return finish(err)
	}
	if err := checkpoint(ctx, d, now, &rep); err != nil {
		return finish(err)
	}
	if rate, err := d.ReadRate(ctx, *rep.Manifest); err != nil {
		rep.Notes = append(rep.Notes, "read rate not measured: "+err.Error())
	} else {
		rep.ReadBytesPerSec = rate
	}
	prevMarkers := []string{"ref"}
	for i := 1; i <= cfg.Restores; i++ {
		if ctx.Err() != nil {
			rep.Notes = append(rep.Notes, "stopped early: "+ctx.Err().Error())
			break
		}
		a := restoreOnce(ctx, d, cfg, now, &rep, fmt.Sprintf("restore-%02d", i), prevMarkers)
		prevMarkers = append(prevMarkers, a.ID)
		rep.Attempts = append(rep.Attempts, a)
	}
	judge(&rep, cfg)
	return finish(nil)
}

func reference(ctx context.Context, d Driver, cfg Config, now func() time.Time, rep *Report) error {
	t0 := now()
	ref, err := d.FreshStart(ctx, "fresh-ref")
	if err != nil {
		return fmt.Errorf("reference start: %w", err)
	}
	rep.ColdStartSeconds = now().Sub(t0).Seconds()
	defer func() { _ = d.Stop(ctx, ref) }()
	if rep.Processes, err = d.Processes(ctx, ref); err != nil {
		return fmt.Errorf("reference processes: %w", err)
	}
	if pc, ok := d.(ProfileChecker); ok {
		rep.Hardened = true
		if rep.ReferenceProfile, err = pc.CheckProfile(ctx, ref); err != nil {
			return fmt.Errorf("reference profile check: %w", err)
		}
	}
	g0 := now()
	defer func() { rep.ReferenceGenerateSeconds = now().Sub(g0).Seconds() }()
	for i, p := range cfg.Prompts {
		out, err := d.Generate(ctx, ref, p)
		if err != nil {
			return fmt.Errorf("reference prompt %d: %w", i, err)
		}
		rep.ReferenceOutputs = append(rep.ReferenceOutputs, out)
	}
	if err := d.WriteMarker(ctx, ref, "ref"); err != nil {
		return fmt.Errorf("reference marker: %w", err)
	}
	return nil
}

func checkpoint(ctx context.Context, d Driver, now func() time.Time, rep *Report) error {
	src, err := d.FreshStart(ctx, "snap-src")
	if err != nil {
		return fmt.Errorf("snapshot source start: %w", err)
	}
	if leak, err := d.HasMarker(ctx, src, "ref"); err != nil || leak {
		_ = d.Stop(ctx, src)
		return fmt.Errorf("snapshot source sees the reference's marker (leak=%v): %v", leak, err)
	}
	t0 := now()
	m, err := d.Checkpoint(ctx, src)
	_ = d.Stop(ctx, src)
	if err != nil {
		return fmt.Errorf("checkpoint: %w", err)
	}
	rep.CheckpointSeconds = now().Sub(t0).Seconds()
	rep.Manifest = &m
	rep.SnapshotBytes = m.TotalBytes
	rep.Runtime = "runc"
	if m.Host.Runtime != "" {
		rep.Runtime = m.Host.Runtime
	}
	return nil
}

func restoreOnce(ctx context.Context, d Driver, cfg Config, now func() time.Time, rep *Report, id string, prev []string) (a Attempt) {
	a.ID = id
	if cfg.DropCaches {
		if err := d.DropCaches(ctx); err != nil {
			a.Error = "drop caches: " + err.Error()
			return a
		}
	}
	t0 := now()
	inst, res, err := d.Restore(ctx, id)
	a.Seconds = now().Sub(t0).Seconds()
	a.Phases, a.Reason = res.Phases, res.Reason
	if err != nil {
		var fb *snapshot.FallbackError
		if errors.As(err, &fb) {
			a.Reason = fb.Reason
		}
		a.Error = err.Error()
		return a
	}
	defer func() {
		_ = d.Stop(ctx, inst)
		mem, err := d.GPUMemoryUsedMiB(ctx)
		if err != nil {
			a.Error = joinErr(a.Error, "gpu memory after stop: "+err.Error())
			a.OK = false
			return
		}
		a.GPUAfterStopMB = mem
	}()
	for _, m := range prev {
		leak, err := d.HasMarker(ctx, inst, m)
		if err != nil {
			a.Error = "marker check: " + err.Error()
			return a
		}
		a.MarkerLeak = a.MarkerLeak || leak
	}
	if a.Processes, err = d.Processes(ctx, inst); err != nil {
		a.Error = "processes: " + err.Error()
		return a
	}
	if pc, ok := d.(ProfileChecker); ok {
		if a.ProfileViolations, err = pc.CheckProfile(ctx, inst); err != nil {
			a.Error = "profile check: " + err.Error()
			return a
		}
	}
	a.OutputsMatch = true
	g0 := now()
	for i, p := range cfg.Prompts {
		out, err := d.Generate(ctx, inst, p)
		if err != nil {
			a.Error = fmt.Sprintf("prompt %d: %v", i, err)
			a.OutputsMatch = false
			return a
		}
		if out != rep.ReferenceOutputs[i] {
			a.OutputsMatch = false
			a.Mismatches = append(a.Mismatches, i)
		}
	}
	a.GenerateSeconds = now().Sub(g0).Seconds()
	if err := d.WriteMarker(ctx, inst, id); err != nil {
		a.Error = "write marker: " + err.Error()
		return a
	}
	a.OK = true
	return a
}

func joinErr(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}

// judge applies the go/no-go criteria.
func judge(rep *Report, cfg Config) {
	var secs []float64
	failed := map[string]bool{}
	for _, a := range rep.Attempts {
		if !a.OK {
			failed["restore_success"] = true
			continue
		}
		rep.Succeeded++
		secs = append(secs, a.Seconds)
		if !a.OutputsMatch {
			failed["output_equality"] = true
		}
		if a.MarkerLeak {
			failed["clean_isolation"] = true
		}
		if a.Processes != rep.Processes {
			failed["multi_process"] = true
		}
		if a.GPUAfterStopMB > cfg.GPUIdleMiB {
			failed["gpu_released"] = true
		}
		if len(a.ProfileViolations) > 0 {
			failed["hardened_profile"] = true
		}
	}
	if len(rep.ReferenceProfile) > 0 {
		failed["hardened_profile"] = true
	}
	if len(rep.Attempts) < cfg.Restores {
		failed["restore_success"] = true
	}
	if len(secs) > 0 {
		rep.P50Seconds = Percentile(secs, 50)
		rep.P95Seconds = Percentile(secs, 95)
		rep.MaxSeconds = slices.Max(secs)
		if rep.P95Seconds > cfg.P95Limit.Seconds() {
			failed["p95_restore_time"] = true
		}
		if rep.P50Seconds > cfg.P50Target.Seconds() {
			rep.Notes = append(rep.Notes, fmt.Sprintf("p50 %.2f s misses the %.0f s recycle target (ADR-127 asks for the reason to be recorded)", rep.P50Seconds, cfg.P50Target.Seconds()))
		}
	}
	if rep.Processes < 2 {
		rep.Notes = append(rep.Notes, "the workload ran a single CUDA process; the multi-process criterion is not exercised")
	}
	for _, k := range []string{"restore_success", "output_equality", "clean_isolation", "multi_process", "gpu_released", "hardened_profile", "p95_restore_time"} {
		if failed[k] {
			rep.Failed = append(rep.Failed, k)
		}
	}
	switch {
	case len(rep.Failed) > 0:
		rep.Verdict = VerdictNoGo
	case rep.Succeeded < cfg.MinRestores:
		rep.Verdict = VerdictIncomplete
	default:
		rep.Verdict = VerdictGo
	}
}

// Percentile is the nearest-rank percentile of the values (p in 0-100).
func Percentile(values []float64, p float64) float64 {
	if len(values) == 0 {
		return 0
	}
	s := slices.Clone(values)
	slices.Sort(s)
	rank := int(math.Ceil(p / 100 * float64(len(s))))
	rank = max(1, min(rank, len(s)))
	return s[rank-1]
}
