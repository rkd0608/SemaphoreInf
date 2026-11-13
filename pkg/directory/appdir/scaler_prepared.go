package appdir

import (
	"context"
	"errors"
	"fmt"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// Organization apps scale through prepared revisions when the controller's provider supports
// them: each allocation is one dedicated worker for the app's active, prepared revision.

type preparedDemand struct {
	appDemand
	revision string
}

// preparedDemand reads demand for organization apps that are open for admission.
func (a *Allocator) preparedDemand(ctx context.Context) ([]preparedDemand, error) {
	rows, err := a.cfg.Store.pool.Query(ctx, `
SELECT g.app,g.tenant_id,g.spec,g.spec_sha256,s.active_revision_id,
  (SELECT COALESCE(sum(r.held),0)::int FROM app_replicas r
     WHERE r.app=g.app AND r.state IN ('starting','ready','draining','recycling')),
  (SELECT count(*)::int FROM app_waiters w WHERE w.app=g.app AND w.expires_at>now()),
  (SELECT count(*)::int FROM app_allocations x
     WHERE x.cluster=$1 AND x.app=g.app AND x.org_revision_id=s.active_revision_id
       AND x.state IN ('intent','running','unknown'))
FROM app_registry g JOIN app_org_revision_state s ON s.org_id=g.tenant_id AND s.app=g.app
WHERE g.state='active' AND left(g.tenant_id,4)='org_' AND s.admission_mode='open'
ORDER BY g.app`, a.cfg.Cluster)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []preparedDemand
	for rows.Next() {
		var d preparedDemand
		if err := rows.Scan(&d.rec.App, &d.rec.TenantID, &d.rec.Spec, &d.rec.SpecSHA256, &d.revision,
			&d.held, &d.waiters, &d.alive); err != nil {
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
			case !errors.Is(err, ErrNoCapacity):
				result = errors.Join(result, fmt.Errorf("allocate prepared %s: %w", d.rec.App, err))
			}
			break
		}
		if d.waiters == 0 && d.alive > desired {
			if id, ok := a.retireIdle(ctx, d.rec, cfg.IdleAfter); ok {
				if err := a.Release(ctx, id); err == nil {
					report.Retired++
				} else {
					result = errors.Join(result, err)
				}
			}
		}
	}
	return result
}
