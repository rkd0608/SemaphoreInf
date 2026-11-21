package appdir

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// copyCleanupEvery is how often the fleet looks for retired revisions' placement copies.
const copyCleanupEvery = 10 * time.Minute

// RunFleet runs a multi-placement controller (ADR-106) until ctx ends or a placement's lease is
// lost (then ErrFenced: the caller rejoins every placement as a new controller). Each tick every
// placement renews its lease, reconciles its own provider and confirms its suspect workers; then
// one fleet pass places and retires workers. cfg.Allocator is unused.
func RunFleet(ctx context.Context, f *Fleet, cfg ScalerConfig) error {
	if f == nil {
		return errors.New("appdir fleet: fleet required")
	}
	if cfg.Tick <= 0 {
		cfg.Tick = time.Second
	}
	if cfg.IdleAfter <= 0 {
		cfg.IdleAfter = time.Minute
	}
	if cfg.StaleGrace <= 0 {
		cfg.StaleGrace = 2 * time.Minute
	}
	if cfg.RetireCooldown <= 0 {
		cfg.RetireCooldown = 2 * time.Minute
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.OutputPurgeEvery <= 0 {
		cfg.OutputPurgeEvery = time.Minute
	}
	f.Logger = cfg.Logger
	lastOK := make([]time.Time, len(f.placements))
	for i := range lastOK {
		lastOK[i] = time.Now()
	}
	ticker := time.NewTicker(cfg.Tick)
	defer ticker.Stop()
	var lastPurge, lastCopyCleanup time.Time
	for {
		healthy := true
		for i, pl := range f.placements {
			a := pl.Allocator
			call, cancel := context.WithTimeout(ctx, a.member.TTL/3)
			err := a.cfg.Store.Renew(call, a.member)
			cancel()
			switch {
			case err == nil:
				lastOK[i] = time.Now()
			case errors.Is(err, ErrFenced) || time.Since(lastOK[i]) >= a.member.TTL:
				cfg.Metrics.leaseLost()
				return ErrFenced
			default:
				cfg.Metrics.renewFailed()
				healthy = false
				continue
			}
			started := time.Now()
			reconciled, err := a.Reconcile(ctx)
			if ctx.Err() == nil {
				cfg.Metrics.observeReconcile(reconciled, err, time.Since(started))
			}
			if err != nil && ctx.Err() == nil {
				cfg.Logger.Warn("allocator reconcile", "placement", pl.Name, "error", err)
			}
			if lost, err := a.ConfirmSuspects(ctx); err != nil && ctx.Err() == nil {
				cfg.Logger.Warn("suspect worker confirmation", "placement", pl.Name, "error", err)
			} else if lost > 0 {
				cfg.Metrics.suspectsLost(lost)
				cfg.Logger.Info("suspect workers confirmed lost", "placement", pl.Name, "workers", lost)
			}
		}
		if healthy {
			started := time.Now()
			report, err := f.ScaleOnce(ctx, cfg)
			if ctx.Err() == nil {
				cfg.Metrics.observeScale(report, err, time.Since(started))
			}
			if err != nil && ctx.Err() == nil {
				cfg.Logger.Warn("fleet scale pass", "error", err)
			} else if report.Allocated+report.Retired+report.ReleasedDead+report.ReleasedStale+report.CandidateAllocated > 0 ||
				report.ProviderFailures != (ProviderCreateFailures{}) {
				cfg.Logger.Info("fleet scale pass", "allocated", report.Allocated, "retired", report.Retired,
					"released_dead", report.ReleasedDead, "released_stale", report.ReleasedStale,
					"candidate_allocated", report.CandidateAllocated, "provider_failures", report.ProviderFailures)
			}
			if replaced, err := f.placements[0].Allocator.cfg.Store.ReconcileReplacements(ctx); err != nil && ctx.Err() == nil {
				cfg.Logger.Warn("worker replacement", "error", err)
			} else if replaced > 0 {
				cfg.Logger.Info("workers replaced", "workers", replaced)
			}
			if time.Since(lastPurge) >= cfg.OutputPurgeEvery {
				lastPurge = time.Now()
				store := f.placements[0].Allocator.cfg.Store
				if _, err := store.PurgeAppOutput(ctx); err != nil && ctx.Err() == nil {
					cfg.Logger.Warn("app output purge", "error", err)
				}
				if _, err := store.PurgeSessionTiming(ctx); err != nil && ctx.Err() == nil {
					cfg.Logger.Warn("session timing purge", "error", err)
				}
			}
			if time.Since(lastCopyCleanup) >= copyCleanupEvery {
				lastCopyCleanup = time.Now()
				f.CleanPlacementCopies(ctx) // background; retired revisions' placement copies
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}
