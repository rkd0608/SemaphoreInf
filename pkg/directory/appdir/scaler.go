package appdir

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// ScalerConfig drives session-demand scaling through the allocator (ADR-061).
type ScalerConfig struct {
	Allocator *Allocator
	Tick      time.Duration
	// IdleAfter is how long a replica must sit ready and empty before it may be scaled away.
	IdleAfter time.Duration
	// MaxAllocations caps the whole cluster's live allocations: the operator's budget bound.
	MaxAllocations int
	// StaleGrace is how long a live prepared worker of a stale, empty allocation may take to
	// stop and confirm its own replicas before the controller retires them and releases it.
	// Zero releases at once. RunScaler defaults it to two minutes.
	StaleGrace time.Duration
	// RetireCooldown is how long after an app's last create no idle replica is retired, so
	// capacity added for a burst is not torn down at once. RunScaler defaults it to two
	// minutes; ScaleOnce treats zero as none.
	RetireCooldown time.Duration
	Logger         *slog.Logger
	// Metrics, when set, records every pass and the cluster's fleet each tick (OPS-04).
	Metrics *ControllerMetrics
	// OutputPurgeEvery spaces the purge of expired or opted-out app output (OPS-03).
	// RunScaler defaults it to one minute.
	OutputPurgeEvery time.Duration
	// ProvisionGrace is how long a provider may take to boot and enroll a worker before the
	// app's own startup timeout begins. A worker with no usable replica after both is dead.
	// Zero suits workers that start at once, such as local containers.
	ProvisionGrace time.Duration
	// Demand adds optional demand inputs: recent refusals, catalog warm floors and headroom
	// (hardening 2026-12-17). Its zero value is today's behaviour.
	Demand DemandPolicy
}

// ScaleReport counts one pass's decisions.
type ScaleReport struct {
	Allocated, Retired, ReleasedDead, ReleasedStale int
	// ReleasedOperator counts graceful release requests that reached provider termination.
	ReleasedOperator int
	// Unallocatable counts prepared revisions with unavailable inputs or incompatible
	// placement. It is not logged per pass.
	Unallocatable int
	// CandidateAllocated counts surge workers started for staged candidates. SurgeRefused
	// counts candidates that could not warm because the app or cluster bound was reached.
	CandidateAllocated, SurgeRefused int
	// QuotaRefused counts creates an organization's fleet limits refused this pass.
	QuotaRefused int
	// NoCapacity counts warm starts the ledger refused because the revision's or app's slot
	// bound is fully held (a dead or released worker keeps its slot until reconciliation)
	// while live supply is below demand. The R7 gpu-echo starvation produced 600s of these
	// with no other evidence (2026-11-23).
	NoCapacity int
	// StartBackoff counts starts deferred after a revision's recent dead starts. StartsHalted
	// counts starts refused because the revision reached its bound of consecutive dead starts.
	StartBackoff, StartsHalted int
	// StartFailedHalted counts starts refused because the revision's start-up failed the same
	// way too often (ADR-144). ReleasedStartFailed counts its workers released.
	StartFailedHalted, ReleasedStartFailed int
	// ProviderFailures counts provider-side outcomes separately from directory quota refusal.
	ProviderFailures ProviderCreateFailures
}

type ProviderCreateFailures struct {
	Capacity, Quota, InvalidProfile, Ambiguous, Rejected, PermissionDenied int
}

// recordCreate reports usable receipts as allocations. A lost receipt still consumes a
// cluster slot until the ledger reconciles it, while a definite rejection leaves it free.
func (r *ScaleReport) recordCreate(a Allocation, surge bool) bool {
	switch a.CreateFailure {
	case ProviderCapacityUnavailable:
		r.ProviderFailures.Capacity++
	case ProviderQuotaExceeded:
		r.ProviderFailures.Quota++
	case ProviderInvalidProfile:
		r.ProviderFailures.InvalidProfile++
	case ProviderCreateAmbiguous:
		r.ProviderFailures.Ambiguous++
	case ProviderCreateRejected:
		r.ProviderFailures.Rejected++
	case ProviderCreatePermissionDenied:
		r.ProviderFailures.PermissionDenied++
	default:
		if surge {
			r.CandidateAllocated++
		} else {
			r.Allocated++
		}
	}
	return a.State == AllocRunning || a.State == AllocUnknown
}

// RunScaler renews the controller lease, reconciles the provider and scales every app, until
// ctx ends or the lease is lost (then ErrFenced: the caller rejoins as a new controller).
func RunScaler(ctx context.Context, cfg ScalerConfig) error {
	a := cfg.Allocator
	if a == nil || cfg.MaxAllocations < 1 {
		return errors.New("appdir scaler: allocator and a cluster allocation cap required")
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
	ticker := time.NewTicker(cfg.Tick)
	defer ticker.Stop()
	lastOK := time.Now()
	var lastPurge time.Time
	for {
		call, cancel := context.WithTimeout(ctx, a.member.TTL/3)
		err := a.cfg.Store.Renew(call, a.member)
		cancel()
		switch {
		case err == nil:
			lastOK = time.Now()
		case errors.Is(err, ErrFenced) || time.Since(lastOK) >= a.member.TTL:
			cfg.Metrics.leaseLost()
			return ErrFenced
		default:
			cfg.Metrics.renewFailed()
		}
		if err == nil {
			started := time.Now()
			reconciled, err := a.Reconcile(ctx)
			if ctx.Err() == nil {
				cfg.Metrics.observeReconcile(reconciled, err, time.Since(started))
			}
			if err != nil && ctx.Err() == nil {
				cfg.Logger.Warn("allocator reconcile", "error", err)
			}
			// A gateway's failed dial asks the provider now, not after the agent lease (ADR-093).
			if lost, err := a.ConfirmSuspects(ctx); err != nil && ctx.Err() == nil {
				cfg.Logger.Warn("suspect worker confirmation", "error", err)
			} else if lost > 0 {
				cfg.Metrics.suspectsLost(lost)
				cfg.Logger.Info("suspect workers confirmed lost", "workers", lost)
			}
			started = time.Now()
			report, err := ScaleOnce(ctx, cfg)
			if ctx.Err() == nil {
				cfg.Metrics.observeScale(report, err, time.Since(started))
				if err := cfg.Metrics.refresh(ctx, a); err != nil && ctx.Err() == nil {
					cfg.Logger.Debug("controller metrics refresh", "error", err)
				}
			}
			if err != nil && ctx.Err() == nil {
				cfg.Logger.Warn("scale pass", "error", err)
			} else if report.Allocated+report.Retired+report.ReleasedDead+report.ReleasedStale+report.ReleasedOperator+report.CandidateAllocated+report.SurgeRefused+report.QuotaRefused+report.NoCapacity+report.StartBackoff+report.StartsHalted+report.StartFailedHalted+report.ReleasedStartFailed > 0 ||
				report.ProviderFailures != (ProviderCreateFailures{}) {
				cfg.Logger.Info("scale pass", "allocated", report.Allocated, "retired", report.Retired, "released_dead", report.ReleasedDead,
					"released_stale", report.ReleasedStale, "released_operator", report.ReleasedOperator, "candidate_allocated", report.CandidateAllocated, "surge_refused", report.SurgeRefused,
					"quota_refused", report.QuotaRefused, "no_capacity", report.NoCapacity, "start_backoff", report.StartBackoff, "starts_halted", report.StartsHalted,
					"start_failed_halted", report.StartFailedHalted, "released_start_failed", report.ReleasedStartFailed,
					"provider_failures", report.ProviderFailures)
			}
			if replaced, err := a.cfg.Store.ReconcileReplacements(ctx); err != nil && ctx.Err() == nil {
				cfg.Logger.Warn("worker replacement", "error", err)
			} else if replaced > 0 {
				cfg.Logger.Info("workers replaced", "workers", replaced)
			}
			if time.Since(lastPurge) >= cfg.OutputPurgeEvery {
				lastPurge = time.Now()
				if purged, err := a.cfg.Store.PurgeAppOutput(ctx); err != nil && ctx.Err() == nil {
					cfg.Logger.Warn("app output purge", "error", err)
				} else if purged > 0 {
					cfg.Logger.Info("app output purged", "tails", purged)
				}
				if _, err := a.cfg.Store.PurgeSessionTiming(ctx); err != nil && ctx.Err() == nil {
					cfg.Logger.Warn("session timing purge", "error", err)
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

type appDemand struct {
	rec                  AppRecord
	spec                 appspec.Spec
	held, waiters, alive int
}

// ScaleOnce makes one pass: release dead or stale allocations, scale up to demand, and scale
// down one idle replica at a time when no session is waiting.
func ScaleOnce(ctx context.Context, cfg ScalerConfig) (ScaleReport, error) {
	a := cfg.Allocator
	var report ScaleReport
	result := a.releasePass(ctx, cfg, &report)
	// 2. Demand per active app.
	apps, err := a.demand(ctx)
	if err != nil {
		return report, errors.Join(result, err)
	}
	clusterOpen, err := a.openAllocations(ctx, "")
	if err != nil {
		return report, errors.Join(result, err)
	}
	for _, d := range apps {
		capacity := d.spec.Capacity()
		needed := d.held + d.waiters
		replicas := (needed + capacity - 1) / capacity
		desired := max(d.spec.Scaling.MinWarm, replicas)
		desired = min(desired, d.spec.Scaling.MaxReplicas)
		for supply := d.alive; supply < desired && clusterOpen < cfg.MaxAllocations; supply++ {
			allocation, err := a.Allocate(ctx, d.rec, d.spec.Scaling.MaxReplicas)
			if err != nil {
				if !errors.Is(err, ErrNoCapacity) {
					result = errors.Join(result, fmt.Errorf("allocate %s: %w", d.rec.App, err))
				}
				break
			}
			if !report.recordCreate(allocation, false) {
				break
			}
			clusterOpen++
		}
		// Scale down only empty capacity, never while sessions wait: every idle surplus replica
		// in one pass, down to the desired count.
		for surplus := d.alive - desired; d.waiters == 0 && surplus > 0; surplus-- {
			id, ok := a.retireIdle(ctx, d.rec, cfg.IdleAfter, cfg.RetireCooldown)
			if !ok {
				break
			}
			if err := a.release(ctx, id, ReleaseIdle); err == nil {
				report.Retired++
			} else {
				result = errors.Join(result, err)
			}
		}
	}
	if err := a.scalePrepared(ctx, cfg, &clusterOpen, &report); err != nil {
		result = errors.Join(result, err)
	}
	return report, result
}

// releasePass releases this cluster's dead workers and drains stale or operator-released ones.
// It is per placement: only the placement's own provider can stop its machines.
func (a *Allocator) releasePass(ctx context.Context, cfg ScalerConfig, report *ScaleReport) error {
	var result error
	// Allocations whose agent never produced a usable replica, or whose app/version is gone.
	dead, retiring, err := a.releasable(ctx, cfg.ProvisionGrace)
	if err != nil {
		return err
	}
	for _, id := range dead {
		if err := a.release(ctx, id, ReleaseDead); err == nil {
			report.ReleasedDead++
		} else {
			result = errors.Join(result, err)
		}
	}
	retiringIDs := make([]string, 0, len(retiring))
	for _, worker := range retiring {
		retiringIDs = append(retiringIDs, worker.id)
	}
	if err := a.clearStaleMarks(ctx, retiringIDs); err != nil {
		result = errors.Join(result, err)
	}
	for _, worker := range retiring {
		if !a.retireStale(ctx, worker.id, cfg.StaleGrace) {
			continue
		}
		if err := a.release(ctx, worker.id, worker.reason); err != nil {
			result = errors.Join(result, err)
		} else if worker.reason == ReleaseOperator {
			report.ReleasedOperator++
		} else if worker.reason == ReleaseStartFailed {
			report.ReleasedStartFailed++
		} else {
			report.ReleasedStale++
		}
	}
	return result
}

// demand reads held sessions, live waiters and live supply for every active app.
func (a *Allocator) demand(ctx context.Context) ([]appDemand, error) {
	rows, err := a.cfg.Store.pool.Query(ctx, `
SELECT `+appColumns+`,
  (SELECT COALESCE(sum(r.held),0)::int FROM app_replicas r
     WHERE r.app=g.app AND r.state IN ('starting','ready','draining','recycling')),
  (SELECT count(*)::int FROM app_waiters w WHERE w.app=g.app AND w.expires_at > now() AND w.reason='capacity'),
  (SELECT count(*)::int FROM app_allocations x
     WHERE x.cluster=$1 AND x.app=g.app AND x.spec_sha256=g.spec_sha256
       AND x.state IN ('intent','running','unknown'))
FROM app_registry g WHERE g.state='active' AND left(g.tenant_id,4)<>'org_' ORDER BY g.app`, a.cfg.Cluster)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []appDemand
	for rows.Next() {
		var d appDemand
		if err := rows.Scan(&d.rec.App, &d.rec.TenantID, &d.rec.Spec, &d.rec.SpecSHA256, &d.rec.State, &d.rec.Version, &d.rec.UpdatedAt, &d.rec.RegistryAuth, &d.held, &d.waiters, &d.alive); err != nil {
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

func (a *Allocator) openAllocations(ctx context.Context, app string) (int, error) {
	var n int
	err := a.cfg.Store.pool.QueryRow(ctx, `
SELECT count(*)::int FROM app_allocations
WHERE cluster=$1 AND ($2='' OR app=$2) AND state IN ('intent','running','unknown','terminating')`, a.cfg.Cluster, app).Scan(&n)
	return n, err
}

type allocationRetirement struct {
	id, reason string
}

// releasable separates startup failures from workers that must drain before release.
func (a *Allocator) releasable(ctx context.Context, grace time.Duration) (dead []string, retiring []allocationRetirement, err error) {
	// A worker of a revision whose start-up failed (ADR-144) is released like a stale one.
	startFailed := "false"
	var guarded bool
	if err := a.cfg.Store.pool.QueryRow(ctx, `SELECT to_regclass('app_revision_start_guards') IS NOT NULL`).Scan(&guarded); err != nil {
		return nil, nil, err
	}
	if guarded {
		startFailed = `x.org_revision_id IS NOT NULL AND ` + startGuardReleasable
	}
	rows, err := a.cfg.Store.pool.Query(ctx, `
SELECT x.allocation_id,x.release_requested_at IS NOT NULL,
  CASE WHEN x.org_revision_id IS NULL THEN (g.app IS NULL OR g.state<>'active' OR g.spec_sha256<>x.spec_sha256)
  -- A prepared worker is stale once its revision is neither active nor the staged candidate
  -- (promoted away, cancelled or superseded), or its app is gone, inactive or suspended.
  ELSE (g.app IS NULL OR g.state<>'active' OR s.org_id IS NULL OR s.admission_mode='suspended'
        OR x.org_revision_id NOT IN (s.active_revision_id,s.desired_revision_id)) END AS stale,
  x.created_at < now() - make_interval(secs => COALESCE((g.spec->'health'->>'startup_timeout_s')::float8, 900) + 30 + $2::float8)
    AND NOT EXISTS (SELECT 1 FROM app_replicas r WHERE r.agent_id=x.allocation_id
                    AND r.state IN ('starting','ready','draining','recycling')) AS dead,
  `+startFailed+` AS start_failed
FROM app_allocations x LEFT JOIN app_registry g ON g.app=x.app
LEFT JOIN app_org_revision_state s ON s.org_id=x.org_id AND s.app=x.app
WHERE x.cluster=$1 AND x.state='running' AND NOT x.orphan`, a.cfg.Cluster, grace.Seconds())
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var operatorRelease, isStale, isDead, isStartFailed bool
		if err := rows.Scan(&id, &operatorRelease, &isStale, &isDead, &isStartFailed); err != nil {
			return nil, nil, err
		}
		switch {
		case operatorRelease:
			retiring = append(retiring, allocationRetirement{id, ReleaseOperator})
		case isStale:
			retiring = append(retiring, allocationRetirement{id, ReleaseStale})
		case isStartFailed:
			retiring = append(retiring, allocationRetirement{id, ReleaseStartFailed})
		case isDead:
			dead = append(dead, id)
		}
	}
	return dead, retiring, rows.Err()
}

// retireStale retires a stale or operator-released worker once it holds no session. A live prepared
// worker first gets up to grace, counted from when the allocation became empty, to stop and
// confirm its own replicas, so its cleanup is observed. After that, or once its lease has
// lapsed, the controller retires the replicas itself.
func (a *Allocator) retireStale(ctx context.Context, id string, grace time.Duration) bool {
	if grace > 0 {
		var waiting bool
		err := a.cfg.Store.inTx(ctx, a.member, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `
WITH busy AS (
  SELECT COALESCE(sum(held),0) > 0 AS held FROM app_replicas WHERE agent_id=$1 AND state NOT IN ('lost','removed')
), marked AS (
  UPDATE app_allocations SET stale_since = CASE WHEN (SELECT held FROM busy) THEN NULL ELSE COALESCE(stale_since, now()) END
  WHERE allocation_id=$1 RETURNING stale_since, org_revision_id
)
SELECT (SELECT held FROM busy) OR (m.org_revision_id IS NOT NULL
  AND m.stale_since > now() - make_interval(secs => $2::float8)
  AND EXISTS (SELECT 1 FROM app_members w WHERE w.member_id=$1 AND w.kind='agent' AND w.expires_at>now())
  AND EXISTS (SELECT 1 FROM app_replicas r WHERE r.agent_id=$1
              AND r.state IN ('starting','ready','draining','recycling','retiring')))
FROM marked m`, id, grace.Seconds()).Scan(&waiting)
		})
		if err != nil || waiting {
			return false
		}
	}
	return a.retireAgentIfEmpty(ctx, id)
}

// clearStaleMarks forgets the grace start of running allocations that are no longer stale.
func (a *Allocator) clearStaleMarks(ctx context.Context, stale []string) error {
	return a.cfg.Store.inTx(ctx, a.member, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE app_allocations SET stale_since=NULL
WHERE cluster=$1 AND stale_since IS NOT NULL AND NOT (allocation_id = ANY($2))`, a.cfg.Cluster, stale)
		return err
	})
}

// retireAgentIfEmpty removes the allocation's replicas only when none holds a session.
func (a *Allocator) retireAgentIfEmpty(ctx context.Context, allocationID string) bool {
	empty := false
	err := a.cfg.Store.inTx(ctx, a.member, func(tx pgx.Tx) error {
		// Lock the agent's replica rows (no aggregate with FOR UPDATE), then check none is busy.
		rows, err := tx.Query(ctx, `
SELECT held FROM app_replicas WHERE agent_id=$1 AND state NOT IN ('lost','removed') FOR UPDATE`, allocationID)
		if err != nil {
			return err
		}
		busy := false
		for rows.Next() {
			var held int
			if err := rows.Scan(&held); err != nil {
				rows.Close()
				return err
			}
			busy = busy || held > 0
		}
		rows.Close()
		if err := rows.Err(); err != nil || busy {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE app_replicas SET state='removed', updated_at=now()
WHERE agent_id=$1 AND state IN ('starting','ready','draining','recycling','failed','retiring') AND held=0`, allocationID)
		empty = err == nil
		return err
	})
	return err == nil && empty
}

// retireCooldownClear is true when no allocation of app $2 in cluster $1 was created within
// the last $5 seconds, so capacity just added for demand is not torn down at once. A recent
// idle retirement does not delay the next: each retired worker has been idle for the full
// idle period already (2026-11-18 local burst: retiring one per cooldown took 321 s).
const retireCooldownClear = `NOT EXISTS (SELECT 1 FROM app_allocations y WHERE y.cluster=$1 AND y.app=$2 AND NOT y.orphan
      AND y.created_at > now() - make_interval(secs => $5::float8))`

// retireIdle atomically retires one current-version replica that has been ready and empty for
// the idle period, so admission can never race it, and returns its allocation.
func (a *Allocator) retireIdle(ctx context.Context, rec AppRecord, idle, cooldown time.Duration) (string, bool) {
	var allocation string
	err := a.cfg.Store.inTx(ctx, a.member, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
UPDATE app_replicas SET state='removed', updated_at=now()
WHERE replica_id = (
  SELECT r.replica_id FROM app_replicas r
  JOIN app_allocations x ON x.allocation_id = r.agent_id AND x.cluster=$1 AND x.state='running'
  WHERE r.app=$2 AND r.spec_sha256=$3 AND r.state='ready' AND r.held=0
    AND r.updated_at < now() - make_interval(secs => $4::float8)
    AND `+retireCooldownClear+`
  ORDER BY r.updated_at LIMIT 1 FOR UPDATE OF r SKIP LOCKED)
  AND state='ready' AND held=0
RETURNING agent_id`, a.cfg.Cluster, rec.App, rec.SpecSHA256, idle.Seconds(), cooldown.Seconds()).Scan(&allocation)
	})
	return allocation, err == nil && allocation != ""
}
