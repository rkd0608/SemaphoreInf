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
}

// preparedDemand reads demand for organization apps that are open or paused. Held sessions
// count only on the active revision: sessions pinned to an older revision drain where they
// are and never need new capacity. A paused app keeps its warm floor but has no waiters.
func (a *Allocator) preparedDemand(ctx context.Context) ([]preparedDemand, error) {
	rows, err := a.cfg.Store.pool.Query(ctx, `
SELECT g.app,g.tenant_id,g.spec,g.spec_sha256,s.active_revision_id,
  (SELECT COALESCE(sum(r.held),0)::int FROM app_replicas r
     WHERE r.app=g.app AND r.org_revision_id=s.active_revision_id
       AND r.state IN ('starting','ready','draining','recycling')),
  (SELECT count(*)::int FROM app_waiters w WHERE w.app=g.app AND w.expires_at>now()),
  (SELECT count(*)::int FROM app_allocations x
     WHERE x.cluster=$1 AND x.app=g.app AND x.org_revision_id=s.active_revision_id
       AND x.state IN ('intent','running','unknown')),
  CASE WHEN s.desired_revision_id<>s.active_revision_id AND EXISTS(
         SELECT 1 FROM app_org_deployment_operations o WHERE o.org_id=s.org_id AND o.app=s.app
           AND o.revision_id=s.desired_revision_id AND o.state='staged')
       THEN s.desired_revision_id ELSE '' END,
  (SELECT count(*)::int FROM app_allocations x
     WHERE x.cluster=$1 AND x.app=g.app AND x.org_revision_id=s.desired_revision_id
       AND s.desired_revision_id<>s.active_revision_id AND x.state IN ('intent','running','unknown'))
FROM app_registry g JOIN app_org_revision_state s ON s.org_id=g.tenant_id AND s.app=g.app
WHERE g.state='active' AND left(g.tenant_id,4)='org_' AND s.admission_mode IN ('open','paused')
ORDER BY g.app`, a.cfg.Cluster)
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

// scalePrepared allocates dedicated workers up to demand and retires idle ones. A revision
// whose artifacts are unprepared or whose pinned secrets are unavailable is skipped until it
// becomes allocatable; that is a release state, not a controller error.
func (a *Allocator) scalePrepared(ctx context.Context, cfg ScalerConfig, clusterOpen *int, report *ScaleReport) error {
	if _, ok := a.cfg.Provider.(PreparedRevisionProvider); !ok {
		return nil
	}
	apps, err := a.preparedDemand(ctx)
	if err != nil {
		return err
	}
	var result error
	for _, d := range apps {
		capacity := d.spec.Capacity()
		replicas := (d.held + d.waiters + capacity - 1) / capacity
		desired := min(max(d.spec.Scaling.MinWarm, replicas), d.spec.Scaling.MaxReplicas)
		for supply := d.alive; supply < desired && *clusterOpen < cfg.MaxAllocations; supply++ {
			_, err := a.AllocatePreparedRevision(ctx, d.rec.TenantID, d.rec.App, d.revision, d.spec.Scaling.MaxReplicas)
			switch {
			case err == nil:
				report.Allocated++
				*clusterOpen++
				continue
			case errors.Is(err, ErrArtifactUnprepared), errors.Is(err, ErrRevisionSecretsUnavailable), errors.Is(err, ErrNotFound):
				report.Unallocatable++
			case errors.Is(err, ErrOrgQuota):
				report.QuotaRefused++
			case !errors.Is(err, ErrNoCapacity):
				result = errors.Join(result, fmt.Errorf("allocate prepared %s: %w", d.rec.App, err))
			}
			break
		}
		if d.candidate != "" && d.candidateAlive == 0 {
			a.warmCandidate(ctx, cfg, d, clusterOpen, report, &result)
		}
		if d.waiters == 0 && d.alive > desired {
			if id, ok := a.retireIdleRevision(ctx, d.rec.App, d.revision, cfg.IdleAfter, cfg.RetireCooldown); ok {
				if err := a.release(ctx, id, ReleaseIdle); err == nil {
					report.Retired++
				} else {
					result = errors.Join(result, err)
				}
			}
		}
	}
	return result
}

// warmCandidate allocates the staged candidate's one surge worker. The cluster budget bound
// is never exceeded for a surge: without room it is refused and counted, and the operator
// can promote only after capacity frees or by choosing a maintenance window.
func (a *Allocator) warmCandidate(ctx context.Context, cfg ScalerConfig, d preparedDemand, clusterOpen *int, report *ScaleReport, result *error) {
	if *clusterOpen >= cfg.MaxAllocations {
		report.SurgeRefused++
		return
	}
	_, err := a.AllocateCandidateSurge(ctx, d.rec.TenantID, d.rec.App, d.candidate, d.spec.Scaling.MaxReplicas)
	switch {
	case err == nil:
		report.CandidateAllocated++
		*clusterOpen++
	case errors.Is(err, ErrNoCapacity):
		report.SurgeRefused++
	case errors.Is(err, ErrOrgQuota):
		report.QuotaRefused++
	case errors.Is(err, ErrArtifactUnprepared), errors.Is(err, ErrRevisionSecretsUnavailable), errors.Is(err, ErrNotFound):
		report.Unallocatable++
	default:
		*result = errors.Join(*result, fmt.Errorf("warm candidate %s: %w", d.rec.App, err))
	}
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
