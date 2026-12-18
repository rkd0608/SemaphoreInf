package appdir

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// Organization apps scale through prepared revisions when the controller's provider supports
// them: each allocation is one dedicated worker for the app's active, prepared revision.

type preparedDemand struct {
	appDemand
	revision string
	// candidate is the staged desired revision when it differs from the active one.
	candidate      string
	candidateAlive int
	// desired is the pass's computed replica count; retirement stops there.
	desired int
}

// preparedDemand reads demand for organization apps that are open or paused. Held sessions
// count only on the active revision: sessions pinned to an older revision drain where they
// are and never need new capacity. A paused app keeps its warm floor but has no waiters.
func (a *Allocator) preparedDemand(ctx context.Context) ([]preparedDemand, error) {
	rows, err := a.cfg.Store.pool.Query(ctx, `
SELECT g.app,g.tenant_id,g.spec,g.spec_sha256,s.active_revision_id,
  (SELECT COALESCE(sum(r.held),0)::int FROM app_replicas r
     WHERE r.app=g.app AND r.org_revision_id=s.active_revision_id
       AND r.state IN ('starting','ready','draining','recycling')
       AND NOT EXISTS (SELECT 1 FROM app_allocations a WHERE a.allocation_id=r.agent_id AND a.release_requested_at IS NOT NULL)),
  (SELECT count(*)::int FROM app_waiters w WHERE w.app=g.app AND w.expires_at>now() AND w.reason='capacity'),
  (SELECT count(*)::int FROM app_allocations x
     WHERE x.cluster = ANY($1) AND x.app=g.app AND x.org_revision_id=s.active_revision_id
       AND x.release_requested_at IS NULL AND x.state IN ('intent','running','unknown')),
  CASE WHEN s.desired_revision_id<>s.active_revision_id AND EXISTS(
         SELECT 1 FROM app_org_deployment_operations o WHERE o.org_id=s.org_id AND o.app=s.app
           AND o.revision_id=s.desired_revision_id AND o.state='staged')
       THEN s.desired_revision_id ELSE '' END,
  (SELECT count(*)::int FROM app_allocations x
     WHERE x.cluster = ANY($1) AND x.app=g.app AND x.org_revision_id=s.desired_revision_id
       AND s.desired_revision_id<>s.active_revision_id AND x.release_requested_at IS NULL
       AND x.state IN ('intent','running','unknown'))
FROM app_registry g JOIN app_org_revision_state s ON s.org_id=g.tenant_id AND s.app=g.app
WHERE g.state='active' AND left(g.tenant_id,4)='org_' AND s.admission_mode IN ('open','paused')
ORDER BY (SELECT x.created_at FROM app_allocations x
          WHERE x.cluster = ANY($1) AND x.org_id=g.tenant_id AND NOT x.orphan
          ORDER BY x.created_at DESC LIMIT 1) NULLS FIRST,
         g.tenant_id,g.app`, a.fleet())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []preparedDemand
	for rows.Next() {
		var d preparedDemand
		if err := rows.Scan(&d.rec.App, &d.rec.TenantID, &d.rec.Spec, &d.rec.SpecSHA256, &d.revision,
			&d.held, &d.waiters, &d.alive, &d.candidate, &d.candidateAlive); err != nil {
			return nil, err
		}
		spec, err := appspec.Parse(d.rec.Spec)
		if err != nil {
			continue // an unparsable record is never scaled
		}
		d.spec = spec
		out = append(out, d)
	}
	return out, rows.Err()
}

type preparedStart struct {
	demand    preparedDemand
	remaining int
	surge     bool
}

type preparedOrgTurn struct {
	org    string
	starts []preparedStart
}

// preparedScheduler is what the prepared scaling pass needs: one allocator, or a fleet of
// placements that routes each start (ADR-106).
type preparedScheduler interface {
	preparedDemand(ctx context.Context) ([]preparedDemand, error)
	// hasRoom reports whether any placement can record another intent.
	hasRoom() bool
	// start tries to record one worker; recorded reports an intent that holds a slot.
	start(ctx context.Context, start preparedStart, report *ScaleReport) (recorded bool, err error)
	// retireOne releases one idle worker of the revision, if one is idle long enough.
	retireOne(ctx context.Context, app, revision string, cfg ScalerConfig) (bool, error)
	// replacementCounts is how many pending replaces add one to desired capacity.
	replacementCounts(ctx context.Context) (map[string]int, error)
	// demandSignals reads the demand policy's extra inputs (refusals, catalog tiers).
	demandSignals(ctx context.Context, p DemandPolicy) (demandSignals, error)
}

// singleScheduler is one allocator: the cluster cap bounds its starts.
type singleScheduler struct {
	a     *Allocator
	open  *int
	limit int
}

func (s singleScheduler) preparedDemand(ctx context.Context) ([]preparedDemand, error) {
	return s.a.preparedDemand(ctx)
}
func (s singleScheduler) hasRoom() bool { return *s.open < s.limit }
func (s singleScheduler) start(ctx context.Context, start preparedStart, report *ScaleReport) (bool, error) {
	recorded, err := s.a.startPrepared(ctx, start, report)
	if recorded {
		*s.open++
	}
	return recorded, err
}

func (s singleScheduler) retireOne(ctx context.Context, app, revision string, cfg ScalerConfig) (bool, error) {
	id, ok := s.a.retireIdleRevision(ctx, app, revision, cfg.IdleAfter, cfg.RetireCooldown)
	if !ok {
		return false, nil
	}
	return true, s.a.release(ctx, id, ReleaseIdle)
}

func (s singleScheduler) replacementCounts(ctx context.Context) (map[string]int, error) {
	return s.a.cfg.Store.pendingReplacements(ctx)
}

func (s singleScheduler) demandSignals(ctx context.Context, p DemandPolicy) (demandSignals, error) {
	return s.a.cfg.Store.readDemandSignals(ctx, p)
}

// scalePrepared allocates dedicated workers up to demand and retires idle ones. A revision
// whose artifacts are unprepared or whose pinned secrets are unavailable is skipped until it
// becomes allocatable; that is a release state, not a controller error.
func (a *Allocator) scalePrepared(ctx context.Context, cfg ScalerConfig, clusterOpen *int, report *ScaleReport) error {
	if _, ok := a.cfg.Provider.(PreparedRevisionProvider); !ok {
		return nil
	}
	return scalePreparedWith(ctx, singleScheduler{a: a, open: clusterOpen, limit: cfg.MaxAllocations}, cfg, report)
}

func scalePreparedWith(ctx context.Context, sched preparedScheduler, cfg ScalerConfig, report *ScaleReport) error {
	apps, err := sched.preparedDemand(ctx)
	if err != nil {
		return err
	}
	var turns []preparedOrgTurn
	var surplus []preparedDemand
	replacing, err := sched.replacementCounts(ctx)
	if err != nil {
		return err
	}
	signals, err := sched.demandSignals(ctx, cfg.Demand)
	if err != nil {
		return err
	}
	for _, d := range apps {
		desired := min(desiredReplicas(d, signals, cfg.Demand, replacing[replacementKey(d.rec.TenantID, d.rec.App, d.revision)]), d.spec.Scaling.MaxReplicas)
		refused := signals.refusals[refusalKey{d.rec.TenantID, d.rec.App}] > 0
		if d.waiters == 0 && !refused && d.alive > desired {
			d.desired = desired
			surplus = append(surplus, d)
		}
		warmCandidate := d.candidate != "" && d.candidateAlive == 0
		if desired <= d.alive && !warmCandidate {
			continue
		}
		if len(turns) == 0 || turns[len(turns)-1].org != d.rec.TenantID {
			turns = append(turns, preparedOrgTurn{org: d.rec.TenantID})
		}
		turn := &turns[len(turns)-1]
		if desired > d.alive {
			turn.starts = append(turn.starts, preparedStart{demand: d, remaining: desired - d.alive})
		}
		if warmCandidate {
			turn.starts = append(turn.starts, preparedStart{demand: d, remaining: 1, surge: true})
		}
	}
	result := startPreparedTurns(ctx, sched, turns, report)
	for _, d := range surplus {
		// Retire every idle surplus worker in one pass, down to the desired count.
		for n := d.alive - d.desired; n > 0; n-- {
			retired, err := sched.retireOne(ctx, d.rec.App, d.revision, cfg)
			if err != nil {
				result = errors.Join(result, err)
				continue
			}
			if !retired {
				break
			}
			report.Retired++
		}
	}
	return result
}

// startPreparedTurns gives each organization one recorded create per round.
// The first round starts with the organization that waited longest since its last
// intent. Refusals use no slot, so the next eligible request can proceed.
func startPreparedTurns(ctx context.Context, sched preparedScheduler, turns []preparedOrgTurn, report *ScaleReport) error {
	for sched.hasRoom() {
		progress := false
		for i := range turns {
			turn := &turns[i]
			for len(turn.starts) > 0 && sched.hasRoom() {
				start := &turn.starts[0]
				recorded, err := sched.start(ctx, *start, report)
				if err != nil {
					// The intent may have committed before the error. Read the
					// ledger again next pass before spending any remaining slots.
					return err
				}
				start.remaining--
				if !recorded || start.remaining == 0 {
					turn.starts = turn.starts[1:]
				}
				if recorded {
					progress = true
					break
				}
			}
		}
		if !progress {
			break
		}
	}
	if !sched.hasRoom() {
		for _, turn := range turns {
			for _, start := range turn.starts {
				if start.surge {
					report.SurgeRefused++
				}
			}
		}
	}
	return nil
}

func (a *Allocator) startPrepared(ctx context.Context, start preparedStart, report *ScaleReport) (bool, error) {
	d := start.demand
	revision := d.revision
	if start.surge {
		revision = d.candidate
	}
	if failed, err := a.deferFailedStart(ctx, revision, report); failed {
		return false, err
	}
	if deferred, err := a.deferDeadStart(ctx, revision, report); deferred {
		return false, err
	}
	var result Allocation
	var err error
	if start.surge {
		result, err = a.AllocateCandidateSurge(ctx, d.rec.TenantID, d.rec.App, d.candidate, d.spec.Scaling.MaxReplicas)
	} else {
		result, err = a.AllocatePreparedRevision(ctx, d.rec.TenantID, d.rec.App, d.revision, d.spec.Scaling.MaxReplicas)
	}
	if placementBlocked(err) {
		a.notePlacementBlock(ctx, d.rec.TenantID, d.rec.App, revision, err)
	}
	switch {
	case err == nil:
		if result.CreateFailure == "" {
			a.clearNoCapacity(d.rec.App, revision)
			if cerr := a.clearPlacementBlock(ctx, revision); cerr != nil {
				a.cfg.Logger.Debug("clear placement block", "revision", revision, "error", cerr)
			}
		}
		return report.recordCreate(result, start.surge), nil
	case errors.Is(err, ErrNoCapacity):
		if start.surge {
			report.SurgeRefused++
		} else {
			report.NoCapacity++
			a.noteNoCapacity(d.rec.App, revision)
		}
	case errors.Is(err, ErrOrgQuota):
		report.QuotaRefused++
	case errors.Is(err, ErrArtifactUnprepared), errors.Is(err, ErrRevisionSecretsUnavailable),
		errors.Is(err, ErrNotFound), errors.Is(err, ErrPlacementUnavailable):
		report.Unallocatable++
	default:
		return false, fmt.Errorf("allocate prepared %s: %w", d.rec.App, err)
	}
	return false, nil
}

// retireIdleRevision atomically retires one replica of revision that has been ready and empty
// for the idle period, so admission can never race it, and returns its allocation.
func (a *Allocator) retireIdleRevision(ctx context.Context, app, revision string, idle, cooldown time.Duration) (string, bool) {
	var allocation string
	err := a.cfg.Store.inTx(ctx, a.member, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
UPDATE app_replicas SET state='removed', updated_at=now()
WHERE replica_id = (
  SELECT r.replica_id FROM app_replicas r
  JOIN app_allocations x ON x.allocation_id = r.agent_id AND x.cluster=$1 AND x.state='running'
    AND x.release_requested_at IS NULL
    AND x.org_revision_id=$3
  WHERE r.app=$2 AND r.org_revision_id=$3 AND r.state='ready' AND r.held=0
    AND r.updated_at < now() - make_interval(secs => $4::float8)
    AND `+retireCooldownClear+`
  ORDER BY r.updated_at LIMIT 1 FOR UPDATE OF r SKIP LOCKED)
  AND state='ready' AND held=0
RETURNING agent_id`, a.cfg.Cluster, app, revision, idle.Seconds(), cooldown.Seconds()).Scan(&allocation)
	})
	return allocation, err == nil && allocation != ""
}

// noteNoCapacity logs a warm start's slot-bound wait once per starvation episode, so a
// revision whose bound is fully held by dead or unconfirmed workers is named in the
// controller log instead of failing with empty evidence (R7 run s5-20261123-1556-a3bc).
// The wait is transient, so unlike a placement block it is in-memory only and clears on
// the revision's next successful create. An entry whose revision is deleted or superseded
// mid-episode lingers until then: bounded by the number of distinct starved revisions,
// never read again, and cleared on process restart.
func (a *Allocator) noteNoCapacity(app, revision string) {
	key := a.cfg.Cluster + "/" + app + "/" + revision
	a.starvedMu.Lock()
	defer a.starvedMu.Unlock()
	if a.starved == nil {
		a.starved = map[string]bool{}
	}
	if a.starved[key] {
		return
	}
	a.starved[key] = true
	a.cfg.Logger.Warn("revision or app slot bound fully held; demand waiting for a live worker",
		"cluster", a.cfg.Cluster, "app", app, "revision", revision)
}

// clearNoCapacity ends the starvation episode for one app/revision.
func (a *Allocator) clearNoCapacity(app, revision string) {
	key := a.cfg.Cluster + "/" + app + "/" + revision
	a.starvedMu.Lock()
	defer a.starvedMu.Unlock()
	delete(a.starved, key)
}

// notePlacementBlock records why the revision cannot be placed and logs it once, when the
// block is first seen. The pass still counts it as unallocatable.
func (a *Allocator) notePlacementBlock(ctx context.Context, org, app, revision string, cause error) {
	fresh, err := a.recordPlacementBlock(ctx, org, app, revision, cause.Error())
	if err != nil {
		a.cfg.Logger.Warn("record placement block", "app", app, "revision", revision, "error", err)
		return
	}
	if fresh {
		a.cfg.Logger.Warn("revision cannot be placed", "organization", org, "app", app, "revision", revision, "reason", cause.Error())
	}
}
