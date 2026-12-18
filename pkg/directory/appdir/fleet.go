package appdir

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/provisioning"
)

// A fleet is one controller over several placements (ADR-106): each placement is one catalog
// profile with its own provider, cluster name, lease and cap. Customers never choose one. Demand
// is counted once across the fleet; each new worker goes to the cheapest placement the revision
// allows that has room and has not just refused; idle workers leave the dearest placement first.

// Placement is one catalog profile in a fleet.
type Placement struct {
	Name           string
	Allocator      *Allocator
	MaxAllocations int
	// Provider and Artifacts are set for a placement with its own artifact store (ADR-112);
	// its workers read only that store's copy of a revision's bundle.
	Provider  string
	Artifacts PlacementStore
	// Supply is populated for operated providers. A missing or expired observation cannot
	// authorize new starts, but never prevents reconciliation or retirement.
	Supply *provisioning.Monitor
}

// Fleet routes prepared starts across placements.
type Fleet struct {
	placements []Placement
	// Cooldown is how long a placement that definitely refused a revision (capacity, quota or
	// an invalid profile) is skipped for it.
	Cooldown time.Duration
	// CopyRetention is how long a retired revision's placement copies stay (default a day).
	CopyRetention time.Duration
	Logger        *slog.Logger
	now           func() time.Time

	mu         sync.Mutex
	cooling    map[string]time.Time // placement + revision → until
	copying    map[string]bool      // placement + revision → background copy running
	copies     sync.WaitGroup
	demandWait map[string]bool // app + revision → demand-wait episode logged
	// stores serializes copy and cleanup per placement, so cleanup never deletes a blob a copy
	// running at the same time has just reused.
	stores            map[string]*sync.Mutex
	inventoryRequired bool
	inventoryOK       map[string]time.Time
}

const defaultPlacementCooldown = 2 * time.Minute

// NewFleet checks that the placements form one fleet: distinct names and clusters, and every
// allocator configured with exactly the fleet's clusters.
func NewFleet(placements []Placement) (*Fleet, error) {
	if len(placements) == 0 {
		return nil, errors.New("appdir fleet: at least one placement required")
	}
	clusters := make([]string, 0, len(placements))
	names := map[string]bool{}
	for _, p := range placements {
		if p.Name == "" || names[p.Name] || p.Allocator == nil || p.MaxAllocations < 1 {
			return nil, errors.New("appdir fleet: placements need distinct names, an allocator and a cap")
		}
		if p.Artifacts != nil && p.Provider == "" {
			return nil, fmt.Errorf("appdir fleet: placement %s has an artifact store but no provider", p.Name)
		}
		names[p.Name] = true
		clusters = append(clusters, p.Allocator.cfg.Cluster)
	}
	sort.Strings(clusters)
	if len(slices.Compact(slices.Clone(clusters))) != len(clusters) {
		return nil, errors.New("appdir fleet: placements need distinct clusters")
	}
	for _, p := range placements {
		fleet := slices.Clone(p.Allocator.fleet())
		sort.Strings(fleet)
		if !slices.Equal(fleet, clusters) {
			return nil, fmt.Errorf("appdir fleet: placement %s does not count the whole fleet", p.Name)
		}
		if _, ok := p.Allocator.cfg.Provider.(PreparedRevisionProvider); !ok {
			return nil, fmt.Errorf("appdir fleet: placement %s does not run prepared revisions", p.Name)
		}
		if p.Supply != nil {
			profiled, ok := p.Allocator.cfg.Provider.(ProfiledProvider)
			if !ok {
				return nil, errors.New("operated placement requires launch identity")
			}
			profile, location := profiled.LaunchProfile()
			scope := p.Supply.Scope()
			if scope.Profile != profile || scope.Placement != location || scope.Epoch != p.Allocator.member.Epoch {
				return nil, errors.New("supply monitor does not match placement incarnation")
			}
			if named, ok := p.Allocator.cfg.Provider.(NamedProvider); ok && scope.Provider != named.ProviderName() {
				return nil, errors.New("supply monitor belongs to another provider")
			}
			p.Allocator.supply = p.Supply
		}
	}
	return &Fleet{
		placements: slices.Clone(placements), Cooldown: defaultPlacementCooldown, Logger: slog.Default(),
		now: time.Now, cooling: map[string]time.Time{}, copying: map[string]bool{}, stores: map[string]*sync.Mutex{},
	}, nil
}

// Placements returns the fleet's placements in configuration order.
func (f *Fleet) Placements() []Placement { return slices.Clone(f.placements) }

func (f *Fleet) inventoryReady(placement string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	age := f.now().Sub(f.inventoryOK[placement])
	return !f.inventoryRequired || (!f.inventoryOK[placement].IsZero() && age >= 0 && age < time.Minute)
}

// hourly is one worker's declared price on a placement for the spec.
func hourly(p Placement, spec appspec.Spec) int64 {
	price := p.Allocator.cfg.Pricing
	return price.InstanceMicrosPerHour + price.GPUMicrosPerHour*int64(spec.GPU.Count)
}

// byPrice orders placements cheapest first (dearest first with desc), configuration order on ties.
func (f *Fleet) byPrice(spec appspec.Spec, desc bool) []int {
	order := make([]int, len(f.placements))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool {
		pi, pj := hourly(f.placements[order[i]], spec), hourly(f.placements[order[j]], spec)
		if desc {
			return pi > pj
		}
		return pi < pj
	})
	return order
}

func coolKey(placement, revision string) string { return placement + "\x00" + revision }

func (f *Fleet) isCooling(placement, revision string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	until, ok := f.cooling[coolKey(placement, revision)]
	if ok && !f.now().Before(until) {
		delete(f.cooling, coolKey(placement, revision))
		return false
	}
	return ok
}

func (f *Fleet) cool(placement, revision string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cooling[coolKey(placement, revision)] = f.now().Add(f.Cooldown)
}

// fleetPass is one scale pass's view: open allocations per placement.
type fleetPass struct {
	f    *Fleet
	open []int
}

func (p *fleetPass) preparedDemand(ctx context.Context) ([]preparedDemand, error) {
	return p.f.placements[0].Allocator.preparedDemand(ctx) // fleet-wide by construction
}

func (p *fleetPass) replacementCounts(ctx context.Context) (map[string]int, error) {
	return p.f.placements[0].Allocator.cfg.Store.pendingReplacements(ctx)
}

func (p *fleetPass) demandSignals(ctx context.Context, policy DemandPolicy) (demandSignals, error) {
	return p.f.placements[0].Allocator.cfg.Store.readDemandSignals(ctx, policy)
}

func (p *fleetPass) hasRoom() bool {
	for i, pl := range p.f.placements {
		if p.open[i] < pl.MaxAllocations {
			return true
		}
	}
	return false
}

// start tries placements cheapest first. A definite refusal cools that placement for the
// revision and moves on in the same pass; a receipt, or an ambiguous create that holds its
// slot, ends the search. Limits that hold across the fleet end it too.
func (p *fleetPass) start(ctx context.Context, start preparedStart, report *ScaleReport) (bool, error) {
	f, d := p.f, start.demand
	revision := d.revision
	if start.surge {
		revision = d.candidate
	}
	// A revision whose start-up keeps failing gets no worker on any placement (ADR-144).
	if failed, err := f.placements[0].Allocator.deferFailedStart(ctx, revision, report); failed {
		return false, err
	}
	var tried, unavailable, ineligible int
	var lastBlock error
	var deferred ScaleReport
	for _, i := range f.byPrice(d.spec, false) {
		pl := f.placements[i]
		if p.open[i] >= pl.MaxAllocations || f.isCooling(pl.Name, revision) {
			continue
		}
		a := pl.Allocator
		if skip, err := a.deferDeadStart(ctx, revision, &deferred); err != nil {
			return false, err
		} else if skip {
			continue
		}
		tried++
		if !f.inventoryReady(pl.Name) {
			unavailable++
			lastBlock = errProviderInventoryPending
			continue
		}
		if pl.Supply != nil && pl.Supply.Reason(f.now()) != "" {
			unavailable++
			lastBlock = errProviderSupplyPending
			continue
		}
		if ready, err := f.placementReady(ctx, pl, revision); err != nil {
			return false, fmt.Errorf("placement %s artifact copy: %w", pl.Name, err)
		} else if !ready {
			unavailable++
			lastBlock = errPlacementCopyPending
			continue
		}
		var result Allocation
		var err error
		if start.surge {
			result, err = a.AllocateCandidateSurge(ctx, d.rec.TenantID, d.rec.App, d.candidate, d.spec.Scaling.MaxReplicas)
		} else {
			result, err = a.AllocatePreparedRevision(ctx, d.rec.TenantID, d.rec.App, d.revision, d.spec.Scaling.MaxReplicas)
		}
		switch {
		case err == nil:
			recorded := report.recordCreate(result, start.surge)
			if recorded {
				p.open[i]++
				if result.CreateFailure == "" {
					f.clearNoCapacity(d.rec.App, revision)
					f.clearDemandWait(d.rec.App, revision)
					if cerr := a.clearPlacementBlock(ctx, revision); cerr != nil {
						f.Logger.Debug("clear placement block", "revision", revision, "error", cerr)
					}
				}
				return true, nil
			}
			// A definite refusal: nothing was created and no slot is held.
			f.cool(pl.Name, revision)
			f.Logger.Info("placement refused a worker; trying the next", "placement", pl.Name, "app", d.rec.App,
				"revision", revision, "reason", string(result.CreateFailure))
			if len(f.placements) == 1 && result.CreateFailure == ProviderCreatePermissionDenied {
				a.notePlacementBlock(ctx, d.rec.TenantID, d.rec.App, revision,
					fmt.Errorf("placement %s: %w", pl.Name, result.CreateFailure))
			}
		case errors.Is(err, ErrPlacementUnavailable):
			unavailable++
			lastBlock = err
			if placementBlocked(err) {
				ineligible++
			}
		case errors.Is(err, ErrNoCapacity):
			if start.surge {
				report.SurgeRefused++
			} else {
				report.NoCapacity++
				a.noteNoCapacity(d.rec.App, revision)
			}
			return false, nil
		case errors.Is(err, ErrOrgQuota):
			report.QuotaRefused++
			return false, nil
		case errors.Is(err, ErrArtifactUnprepared), errors.Is(err, ErrRevisionSecretsUnavailable), errors.Is(err, ErrNotFound):
			report.Unallocatable++
			return false, nil
		default:
			return false, fmt.Errorf("allocate prepared %s on %s: %w", d.rec.App, pl.Name, err)
		}
	}
	switch {
	case tried == 0:
		report.StartBackoff += deferred.StartBackoff
		report.StartsHalted += deferred.StartsHalted
	case unavailable == tried:
		// Nothing could start this pass. The revision is blocked only when every placement
		// in the fleet is permanently unable to serve it; a placement skipped as full,
		// cooling or deferred, or waiting on a copy, makes this a wait, not a block (R6,
		// 2026-11-22: a disallowed placement's rejection became a revision-wide block while
		// the eligible placement merely cooled, aborting MC-03/05 before any check).
		report.Unallocatable++
		if ineligible == len(f.placements) {
			f.placements[0].Allocator.notePlacementBlock(ctx, d.rec.TenantID, d.rec.App, revision, lastBlock)
		}
		// A demanded start that no placement can serve must say why, once per episode: a
		// copy-pending wait used to be fully silent for up to two hours (R7 run
		// s5-20261123-1838-5bd3 starved 600s with zero evidence).
		f.noteDemandWait(d.rec.App, revision, lastBlock)
		if ineligible == len(f.placements) {
			f.placements[0].Allocator.notePlacementBlock(ctx, d.rec.TenantID, d.rec.App, revision, lastBlock)
		}
	}
	return false, nil
}

// clearNoCapacity ends the starvation episode on every placement, so a create on one
// placement re-arms the warning on the others. The note stays per-allocator: only the
// placement that refused logs the wait.
func (f *Fleet) clearNoCapacity(app, revision string) {
	for _, pl := range f.placements {
		pl.Allocator.clearNoCapacity(app, revision)
	}
}

// noteDemandWait warns once per episode that a demanded start is waiting on placements
// (a pending artifact copy, or a profile that cannot serve the revision). The episode
// clears on the revision's next successful create.
func (f *Fleet) noteDemandWait(app, revision string, cause error) {
	key := coolKey("wait", app+"\x00"+revision)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.demandWait == nil {
		f.demandWait = map[string]bool{}
	}
	if f.demandWait[key] {
		return
	}
	f.demandWait[key] = true
	reason := "unknown"
	if cause != nil {
		reason = cause.Error()
	}
	f.Logger.Warn("no placement can start the revision yet; waiting", "app", app, "revision", revision, "reason", reason)
}

// clearDemandWait ends the demand-wait episode for one app/revision.
func (f *Fleet) clearDemandWait(app, revision string) {
	key := coolKey("wait", app+"\x00"+revision)
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.demandWait, key)
}

// retireOne releases an idle worker from the dearest placement that has one.
func (p *fleetPass) retireOne(ctx context.Context, app, revision string, cfg ScalerConfig) (bool, error) {
	for _, i := range p.f.byPrice(appspec.Spec{}, true) {
		a := p.f.placements[i].Allocator
		id, ok := a.retireIdleRevision(ctx, app, revision, cfg.IdleAfter, cfg.RetireCooldown)
		if !ok {
			continue
		}
		p.open[i]--
		return true, a.release(ctx, id, ReleaseIdle)
	}
	return false, nil
}

// ScaleOnce makes one fleet pass: each placement releases its own dead and stale workers,
// then one demand pass places new workers and retires idle ones across the fleet. Legacy
// (unprepared) apps are not scaled by a fleet.
func (f *Fleet) ScaleOnce(ctx context.Context, cfg ScalerConfig) (ScaleReport, error) {
	var report ScaleReport
	var result error
	pass := &fleetPass{f: f, open: make([]int, len(f.placements))}
	for i, pl := range f.placements {
		if err := pl.Allocator.releasePass(ctx, cfg, &report); err != nil {
			result = errors.Join(result, fmt.Errorf("%s: %w", pl.Name, err))
		}
		open, err := pl.Allocator.openAllocations(ctx, "")
		if err != nil {
			return report, errors.Join(result, err)
		}
		pass.open[i] = open
	}
	if err := scalePreparedWith(ctx, pass, cfg, &report); err != nil {
		result = errors.Join(result, err)
	}
	return report, result
}
