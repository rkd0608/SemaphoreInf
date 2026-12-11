package appdir

import (
	"context"
	"errors"
	"github.com/semaphoreinf/platform/pkg/provisioning"
	"log/slog"
	"sync"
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
	// Observation is off the reconciliation loop: one bounded reader per configured profile.
	ctx, cancelSupply := context.WithCancel(ctx)
	var observers sync.WaitGroup
	defer func() { cancelSupply(); observers.Wait() }()
	f.mu.Lock()
	f.inventoryRequired = true
	f.inventoryOK = map[string]time.Time{}
	f.mu.Unlock()
	fenced := make(chan struct{}, 1)
	inventorySlots := make(chan struct{}, 4)
	// A slow or denied supplier cannot block another supplier's reconciliation, lease
	// renewal or starts. Each placement must first complete its own inventory pass, and
	// loses start eligibility if that inventory becomes stale. Existing workers remain owned.
	for _, pl := range f.placements {
		observers.Add(1)
		go func(pl Placement) {
			defer observers.Done()
			for {
				call, cancel := context.WithTimeout(ctx, 15*time.Second)
				select {
				case inventorySlots <- struct{}{}:
				case <-call.Done():
					cancel()
					if ctx.Err() != nil {
						return
					}
					continue
				}
				started := time.Now()
				report, err := pl.Allocator.Reconcile(call)
				if ctx.Err() == nil {
					cfg.Metrics.observeReconcile(report, err, time.Since(started))
				}
				if err == nil {
					f.mu.Lock()
					f.inventoryOK[pl.Name] = time.Now()
					f.mu.Unlock()
					_, err = pl.Allocator.ConfirmSuspects(call)
				}
				<-inventorySlots
				cancel()
				if errors.Is(err, ErrFenced) {
					select {
					case fenced <- struct{}{}:
					default:
					}
					return
				}
				if err != nil && ctx.Err() == nil {
					slog.Warn("placement inventory unavailable; new starts require fresh inventory", "placement", pl.Name)
				}
				timer := time.NewTimer(5 * time.Second)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
		}(pl)
	}
	for _, pl := range f.placements {
		if pl.Supply == nil {
			continue
		}
		observers.Add(1)
		go func(pl Placement) {
			defer observers.Done()
			backoff := time.Second
			for {
				err := pl.Supply.Run(ctx, func(call context.Context, snapshot provisioning.Snapshot) error {
					return pl.Allocator.cfg.Store.RecordProviderSupply(call, pl.Allocator.member, snapshot)
				})
				if ctx.Err() != nil || errors.Is(err, ErrFenced) {
					return
				}
				slog.Warn("provider supply persistence unavailable; new starts remain gated", "placement", pl.Name)
				timer := time.NewTimer(backoff)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
				backoff = min(30*time.Second, 2*backoff)
			}
		}(pl)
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
		case <-fenced:
			return ErrFenced
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}
