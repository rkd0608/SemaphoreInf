package appdir

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The controller logs a fleet health summary every minute so the platform's alarms can watch
// what customers feel: GPU machines that cost money but serve nobody, and replicas that fail to
// start. CloudWatch metric filters read the numbers from the log line (see
// infra/terraform/staging/observability.tf); nothing here sends metrics itself.

// HealthSummary is one reading of fleet health.
type HealthSummary struct {
	// GPUAllocations counts live GPU machines: booting, running or not yet seen by the provider.
	GPUAllocations int `json:"gpu_allocations"`
	// GPUAllocationsUnready counts those older than the summary's unready age with no ready (or
	// recycling) replica: a machine that never came up, or one whose replica died.
	GPUAllocationsUnready int `json:"gpu_allocations_unready"`
	// OldestUnreadyMinutes is the age of the oldest such machine; 0 when there is none.
	OldestUnreadyMinutes int `json:"oldest_unready_minutes"`
	// ReplicaStarts counts replicas that entered starting within the window.
	ReplicaStarts int `json:"replica_starts"`
	// ReplicaStartFailures counts organization replicas whose start failed within the window.
	ReplicaStartFailures int `json:"replica_start_failures"`
}

// healthTimelineScan bounds the replica timeline rows read for start counts: the newest rows are
// read through the primary key, so the query stays cheap however long the timeline grows.
const healthTimelineScan = 20000

// HealthSummary reads fleet health. unreadyAfter is how long a GPU machine may run without a
// ready replica before it counts as unready; window is the start counting window.
func (s *Store) HealthSummary(ctx context.Context, unreadyAfter, window time.Duration) (HealthSummary, error) {
	if unreadyAfter <= 0 || window <= 0 {
		return HealthSummary{}, fmt.Errorf("%w: health summary durations must be positive", ErrInvalid)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var h HealthSummary
	err := s.readOnlySnapshot(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
WITH gpu AS (
  SELECT a.allocation_id, a.created_at,
         EXISTS (SELECT 1 FROM app_replicas r WHERE r.agent_id=a.allocation_id AND r.state IN ('ready','recycling')) AS serving
  FROM app_allocations a
  JOIN app_org_revisions v ON v.revision_id=a.org_revision_id
  WHERE a.state IN ('intent','unknown','running')
    AND COALESCE(NULLIF(v.spec->'gpu'->>'count','')::int, 0) > 0
)
SELECT count(*),
       count(*) FILTER (WHERE NOT serving AND created_at < clock_timestamp() - $1::interval),
       COALESCE(floor(extract(epoch FROM clock_timestamp() - min(created_at) FILTER (
         WHERE NOT serving AND created_at < clock_timestamp() - $1::interval)) / 60), 0)::int
FROM gpu`, unreadyAfter).Scan(&h.GPUAllocations, &h.GPUAllocationsUnready, &h.OldestUnreadyMinutes); err != nil {
			return fmt.Errorf("gpu allocations: %w", err)
		}
		if err := tx.QueryRow(ctx, `
SELECT count(*) FILTER (WHERE name='starting' AND at >= clock_timestamp() - $1::interval)
FROM (SELECT name, at FROM app_replica_timeline WHERE kind='state' ORDER BY seq DESC LIMIT $2) recent`,
			window, healthTimelineScan).Scan(&h.ReplicaStarts); err != nil {
			return fmt.Errorf("replica starts: %w", err)
		}
		if err := tx.QueryRow(ctx, `
SELECT count(*) FROM app_replicas
WHERE org_start_failed_at >= clock_timestamp() - $1::interval`, window).Scan(&h.ReplicaStartFailures); err != nil {
			return fmt.Errorf("replica start failures: %w", err)
		}
		return nil
	})
	return h, err
}
