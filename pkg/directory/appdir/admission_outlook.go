package appdir

import (
	"context"
	"time"
)

// AdmissionOutlook is what the gateway needs to decide whether a waiting session should keep
// waiting (ADR-090).
type AdmissionOutlook struct {
	// Coming is true while the app has capacity in transition: a replica starting or
	// recycling, a drained replica about to recycle, or a worker allocated but not yet
	// serving. Each transition ends on its own failure bounds, so waiting on it needs no
	// separate timeout.
	Coming bool
	// TypicalStart is the median of the app's recent replica starts and recycles, from the
	// replica timeline. Zero when there is no history.
	TypicalStart time.Duration
	// ComingSince is when the earliest capacity in transition began: a starting or recycling
	// replica's last state change on the timeline, or the creation of a worker with no replica
	// yet. With TypicalStart it estimates when the next slot opens. Zero when unknown.
	ComingSince time.Time
}

const outlookStartSamples = 20

// AdmissionOutlook reads the app's capacity in transition and its typical start time.
func (s *Store) AdmissionOutlook(ctx context.Context, app string) (AdmissionOutlook, error) {
	var out AdmissionOutlook
	var since *time.Time
	err := s.pool.QueryRow(ctx, `
SELECT EXISTS (
    SELECT 1 FROM app_replicas r
    WHERE r.app=$1 AND (r.state IN ('starting','recycling') OR (r.state='draining' AND r.held=0)))
  OR EXISTS (
    SELECT 1 FROM app_allocations x
    WHERE x.app=$1 AND x.state IN ('intent','running','unknown')
      AND NOT EXISTS (SELECT 1 FROM app_replicas r WHERE r.agent_id=x.allocation_id AND r.state='ready')),
  (SELECT min(x.created_at) FROM app_allocations x
   WHERE x.app=$1 AND x.state IN ('intent','running','unknown')
     AND NOT EXISTS (SELECT 1 FROM app_replicas r WHERE r.agent_id=x.allocation_id))`,
		app).Scan(&out.Coming, &since)
	if err != nil {
		return out, err
	}
	if since != nil && out.Coming {
		out.ComingSince = *since
	}
	var timeline bool
	if err := s.pool.QueryRow(ctx, `SELECT to_regclass('app_replica_timeline') IS NOT NULL`).Scan(&timeline); err != nil || !timeline {
		return out, err
	}
	var started *time.Time
	if err := s.pool.QueryRow(ctx, `
SELECT min(t.at) FROM app_replicas r
JOIN LATERAL (
  SELECT t.at FROM app_replica_timeline t
  WHERE t.replica_id = r.replica_id AND t.kind = 'state' AND t.name IN ('starting','recycling')
  ORDER BY t.seq DESC LIMIT 1) t ON true
WHERE r.app = $1 AND r.state IN ('starting','recycling')`, app).Scan(&started); err != nil {
		return out, err
	}
	if started != nil && out.Coming && (out.ComingSince.IsZero() || started.Before(out.ComingSince)) {
		out.ComingSince = *started
	}
	var median float64
	err = s.pool.QueryRow(ctx, `
SELECT COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY seconds), 0)::float8 FROM (
  SELECT EXTRACT(EPOCH FROM g.at - b.at) AS seconds
  FROM app_replica_timeline g
  JOIN app_replicas r ON r.replica_id = g.replica_id AND r.app = $1
  JOIN LATERAL (
    SELECT t.at FROM app_replica_timeline t
    WHERE t.replica_id = g.replica_id AND t.kind = 'state' AND t.name IN ('starting','recycling') AND t.seq < g.seq
    ORDER BY t.seq DESC LIMIT 1) b ON true
  WHERE g.kind = 'gateway_path' AND g.name = 'healthy'
  ORDER BY g.seq DESC LIMIT $2) recent`, app, outlookStartSamples).Scan(&median)
	out.TypicalStart = time.Duration(median * float64(time.Second))
	return out, err
}
