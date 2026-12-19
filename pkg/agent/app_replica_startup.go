package agent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

// The startup contract on one replica (ADR-153): progress watching and phase steps, and the
// startup cache mount. Every piece is inert for a spec without a startup block.

// StartupCacheReporter records a cache outcome (hit, miss or captured) on the replica's start
// timeline. It only informs, so it cannot fail a start.
type StartupCacheReporter func(ctx context.Context, outcome string)

// GPUFactsReader reads the replica's own GPU set, for the startup cache key.
type GPUFactsReader func(ctx context.Context, gpus []string) ([]GPUReading, error)

// NvidiaSMIGPUFacts reads the facts of the given GPUs through nvidia-smi.
func NvidiaSMIGPUFacts(ctx context.Context, gpus []string) ([]GPUReading, error) {
	all, err := SampleGPUs(ctx, "nvidia-smi", gpus...)
	if err != nil {
		return nil, err
	}
	return SetReadings(all, gpus)
}

// watchStartup sets up progress watching and phase reading for a spec that asks for them.
func (r *AppReplica) watchStartup(spec appspec.Spec) {
	b := spec.StartupBudgets()
	if spec.Startup == nil || (b.Progress == 0 && !spec.Startup.StdoutPhases()) {
		return
	}
	p := NewStartupProgress()
	r.supervisor.Progress = p
	r.supervisor.ProgressSilence = b.Progress
	r.supervisor.ProgressLimit = b.AppLimit
	if b.Progress > 0 {
		r.supervisor.Healthy = progressHealthy(p)
	}
	if spec.Startup.StdoutPhases() {
		// Output is the bounded tail, or nil for a secret-bearing replica whose output is
		// never kept; the phase reader keeps only phase names either way.
		if r.output != nil {
			r.supervisor.Output = io.MultiWriter(r.output, p)
		} else {
			r.supervisor.Output = p
		}
	}
}

// observePhases records reported engine phases as replica steps during this start. An end
// returns the step to application_startup, so the time after the last phase is not counted
// as that phase. Recording only informs: a failed checkpoint does not fail the start here.
func (r *AppReplica) observePhases(ctx context.Context, observe appcontrol.StartupObserver) {
	r.supervisor.OnPhase = func(e PhaseEvent) {
		phase := appcontrol.StartupApplication
		if e.Start {
			phase = EnginePhase(e.Name)
		}
		if !appcontrol.ValidEnginePhase(phase) && phase != appcontrol.StartupApplication {
			return // a non-standard name is progress, not a timeline step
		}
		_ = observe(ctx, phase)
	}
}

// prepareStartupCache restores the startup cache for this replica before its container is
// created. Any failure leaves the replica without a cache mount, never without a start.
func (r *AppReplica) prepareStartupCache(ctx context.Context, observe appcontrol.StartupObserver) error {
	if r.spec.Startup == nil || r.spec.Startup.Cache == nil || r.opts.StartupCaches == nil || r.cache != nil {
		return nil
	}
	if err := observe(ctx, appcontrol.StartupCache); err != nil {
		return err
	}
	began := time.Now()
	key := ""
	if facts := r.opts.GPUFacts; facts != nil || r.spec.GPU.Count == 0 {
		var set []GPUReading
		var err error
		if r.spec.GPU.Count > 0 {
			set, err = facts(ctx, r.opts.GPUs)
		}
		if err == nil {
			var in StartupCacheKeyInput
			if in, err = StartupCacheKeyFor(r.spec, set); err == nil {
				key, err = in.Key()
			}
		}
		if err != nil && !errors.Is(err, ErrStartupCacheUnkeyed) {
			slog.Warn("startup cache key unavailable", "replica", r.name, "error", err)
		}
	}
	mount, err := r.opts.StartupCaches.Prepare(ctx, r.name, r.spec, key)
	if err != nil {
		slog.Warn("startup cache unavailable; starting without one", "replica", r.name, "error", err)
		return nil
	}
	r.cache = mount
	slog.Info("startup cache prepared", "replica", r.name, "outcome", mount.Outcome, "reason", mount.Reason,
		"seconds", time.Since(began).Seconds())
	if r.opts.ReportStartupCache != nil {
		r.opts.ReportStartupCache(ctx, mount.Outcome)
	}
	return nil
}

// startupCacheArgs are the Docker create flags for the cache mount and its default variables.
func (r *AppReplica) startupCacheArgs() []string {
	if r.cache == nil {
		return nil
	}
	args := []string{"--mount", "type=bind,source=" + r.cache.Source + ",target=" + r.cache.Target + ",bind-recursive=disabled"}
	for _, env := range r.cache.Env {
		args = append(args, "--env", env)
	}
	return args
}

// CaptureStartupCache captures this replica's startup cache if it is the first ready start of
// its key. The caller runs it after readiness, the gateway probe and a quiet period. It
// reports captured on success.
func (r *AppReplica) CaptureStartupCache(ctx context.Context) (bool, error) {
	r.mu.Lock()
	caches := r.opts.StartupCaches
	if !r.ready || r.closed || caches == nil || !r.cache.ShouldCapture() {
		r.mu.Unlock()
		return false, nil
	}
	// Capture works on a copy, so the long read never holds the replica's lock; the
	// replica's own mount is marked first, so a second call cannot capture again.
	work := *r.cache
	r.cache.capture = false
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r.cancelCapture = cancel
	r.mu.Unlock()
	captured, err := caches.Capture(ctx, &work)
	r.mu.Lock()
	r.cancelCapture = nil
	if r.cache != nil {
		r.cache.Outcome, r.cache.Reason = work.Outcome, work.Reason
	}
	r.mu.Unlock()
	if captured && r.opts.ReportStartupCache != nil {
		r.opts.ReportStartupCache(ctx, StartupCacheCaptured)
	}
	return captured, err
}

// stopCaptureLocked cancels a running capture; the caller holds r.mu.
func (r *AppReplica) stopCaptureLocked() {
	if r.cancelCapture != nil {
		r.cancelCapture()
	}
}

// StartupCacheOutcome is hit, miss or captured, or "" for a replica without a cache.
func (r *AppReplica) StartupCacheOutcome() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cache == nil {
		return ""
	}
	return r.cache.Outcome
}

// releaseStartupCache removes the replica's cache directory once its container is gone.
func (r *AppReplica) releaseStartupCache() error {
	if r.cache == nil || r.opts.StartupCaches == nil {
		return nil
	}
	if err := r.opts.StartupCaches.Release(r.cache); err != nil {
		return err
	}
	r.cache = nil
	return nil
}
