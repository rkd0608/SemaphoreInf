package appdir

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

// OrgAppRuntime is the bounded, tenant-safe operating view used by app status.
type OrgAppRuntime struct {
	Revisions      []AppRevisionRuntime   `json:"revisions"`
	Replicas       []AppReplicaRuntime    `json:"replicas"`
	Allocations    []AppAllocationRuntime `json:"allocations"`
	RecentFailures []DiagnosticFailure    `json:"recent_failures"`
	// PlacementBlocked says why no worker starts for the active or desired revision.
	PlacementBlocked          *PlacementBlock `json:"placement_blocked,omitempty"`
	CleanupPendingAllocations int             `json:"cleanup_pending_allocations"`
	ReplicasTruncated         bool            `json:"replicas_truncated"`
	AllocationsTruncated      bool            `json:"allocations_truncated"`
	DetachedSessions          int             `json:"detached_sessions,omitempty"`
	NextReconnectDeadline     *time.Time      `json:"next_reconnect_deadline,omitempty"`
}

type AppRevisionRuntime struct {
	RevisionID  string `json:"revision_id"`
	Active      bool   `json:"active"`
	Desired     bool   `json:"desired"`
	Preparation string `json:"preparation"`
	Readiness   string `json:"readiness"`
	// PreparationFailure is the last automatic preparation failure, when preparation failed.
	PreparationFailure string `json:"preparation_failure,omitempty"`
	// StartFailed is set when the crash-loop guard failed the revision's start-up (ADR-144).
	StartFailed *RevisionStartFailure `json:"start_failed,omitempty"`
}

type AppReplicaRuntime struct {
	ReplicaID      string `json:"replica_id"`
	RevisionID     string `json:"revision_id"`
	AllocationID   string `json:"allocation_id,omitempty"`
	Generation     int64  `json:"generation"`
	Phase          string `json:"phase"`
	StartupPhase   string `json:"startup_phase,omitempty"`
	CapacitySlots  int    `json:"capacity_slots"`
	HeldSlots      int    `json:"held_slots"`
	AvailableSlots int    `json:"available_slots"`
	// LaunchedAt is when the replica's worker allocation was created, as the console's worker
	// list reports it. Replicas on a local agent have no allocation and no launch time.
	LaunchedAt *time.Time `json:"launched_at,omitempty"`
}

type AppAllocationRuntime struct {
	AllocationID       string     `json:"allocation_id"`
	RevisionID         string     `json:"revision_id"`
	Phase              string     `json:"phase"`
	ReleaseRequestedAt *time.Time `json:"release_requested_at,omitempty"`
	// Weights is the worker's weight download while it starts, until the weights are verified.
	Weights *WeightProgress `json:"weights,omitempty"`
	// Start is the worker's first start, phase by phase (ADR-150).
	Start *StartTimeline `json:"start,omitempty"`
	// weightBytes is the size the worker reported for its weights, kept for its timeline.
	weightBytes int64
}

const appRuntimeInstanceLimit = 50

func readOrgAppRuntime(ctx context.Context, tx pgx.Tx, org, app string) (*OrgAppRuntime, error) {
	status := &OrgAppRuntime{}
	if err := tx.QueryRow(ctx, `
SELECT count(*)::int,min(detached_until) FROM app_sessions
WHERE tenant_id=$1 AND app=$2 AND state='connected' AND detached_until IS NOT NULL`, org, app).
		Scan(&status.DetachedSessions, &status.NextReconnectDeadline); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
SELECT v.revision_id, v.revision_id=s.active_revision_id, v.revision_id=s.desired_revision_id,
  CASE WHEN v.spec->>'artifacts' IS NULL THEN 'not_required'
       WHEN p.prepared_at IS NOT NULL THEN 'prepared'
       WHEN p.expires_at>statement_timestamp() THEN 'preparing'
       WHEN p.attempts>=`+fmt.Sprint(MaxArtifactPreparationAttempts)+` THEN 'failed'
       WHEN p.job_id IS NOT NULL AND p.failure_reason<>'' THEN 'retrying'
       WHEN p.job_id IS NOT NULL THEN 'expired'
       ELSE 'pending' END,
  CASE WHEN states.ready THEN 'ready'
       WHEN states.probe_pending THEN 'gateway_probe_pending'
       WHEN states.starting THEN 'starting'
       ELSE 'waiting_for_replica' END,
  CASE WHEN p.prepared_at IS NULL THEN COALESCE(p.failure_reason,'') ELSE '' END
FROM app_org_revision_state s
JOIN app_org_revisions v ON v.org_id=s.org_id AND v.app=s.app AND v.revision_id IN (s.active_revision_id,s.desired_revision_id)
LEFT JOIN app_org_artifact_preparation p ON p.org_id=v.org_id AND p.app=v.app
 AND p.revision_id=v.revision_id AND p.spec_sha256=v.spec_sha256
CROSS JOIN LATERAL (
  SELECT bool_or(r.state='ready' AND `+replicaIngressReady+`) AS ready,
         bool_or(r.state='ready' AND NOT COALESCE(`+replicaIngressReady+`,false)) AS probe_pending,
         bool_or(r.state IN ('starting','recycling')) AS starting
  FROM app_replicas r JOIN app_members m ON m.member_id=r.agent_id AND m.epoch=r.agent_epoch
  WHERE r.org_revision_id=v.revision_id AND r.app=v.app AND r.spec_sha256=v.spec_sha256
    AND m.expires_at>statement_timestamp()
) states
WHERE s.org_id=$1 AND s.app=$2
ORDER BY (v.revision_id=s.active_revision_id) DESC, v.revision_id`, org, app)
	if err != nil {
		return nil, err
	}
	status.Revisions, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (AppRevisionRuntime, error) {
		var r AppRevisionRuntime
		err := row.Scan(&r.RevisionID, &r.Active, &r.Desired, &r.Preparation, &r.Readiness, &r.PreparationFailure)
		return r, err
	})
	if err != nil {
		return nil, err
	}
	for i := range status.Revisions {
		if status.Revisions[i].StartFailed, err = readStartGuard(ctx, tx, org, app, status.Revisions[i].RevisionID); err != nil {
			return nil, err
		}
		if status.Revisions[i].StartFailed != nil {
			status.Revisions[i].Readiness = "start_failed"
		}
	}
	rows, err = tx.Query(ctx, `
SELECT r.replica_id,v.revision_id,COALESCE(a.allocation_id,''),r.generation,
  CASE WHEN r.state IN ('starting','ready','recycling') AND NOT COALESCE(m.expires_at>statement_timestamp(),false) THEN 'lease_expired'
       WHEN r.state='ready' AND NOT COALESCE(`+replicaIngressReady+`,false) THEN 'gateway_probe_pending'
       ELSE r.state END,
  COALESCE(r.org_start_phase,''),r.capacity,r.held,
  CASE WHEN v.revision_id=s.active_revision_id AND r.spec_sha256=g.spec_sha256
       AND r.state='ready' AND m.expires_at>statement_timestamp()
       AND `+replicaIngressReady+` AND s.admission_mode='open' AND g.state='active'
       THEN r.capacity-r.held ELSE 0 END,
  a.created_at
FROM app_org_revision_state s
JOIN app_org_revisions v ON v.org_id=s.org_id AND v.app=s.app
JOIN app_registry g ON g.tenant_id=s.org_id AND g.app=s.app
JOIN app_replicas r ON r.org_revision_id=v.revision_id AND r.app=v.app
LEFT JOIN app_members m ON m.member_id=r.agent_id AND m.epoch=r.agent_epoch
LEFT JOIN app_allocations a ON a.allocation_id=r.agent_id AND a.org_id=s.org_id AND a.app=s.app
WHERE s.org_id=$1 AND s.app=$2 AND r.state NOT IN ('removed','lost')
ORDER BY r.updated_at DESC,r.replica_id LIMIT $3`, org, app, appRuntimeInstanceLimit+1)
	if err != nil {
		return nil, err
	}
	status.Replicas, err = pgx.CollectRows(rows, pgx.RowToStructByPos[AppReplicaRuntime])
	if err != nil {
		return nil, err
	}
	if len(status.Replicas) > appRuntimeInstanceLimit {
		status.ReplicasTruncated = true
		status.Replicas = status.Replicas[:appRuntimeInstanceLimit]
	}
	if err := readAppRuntimeAllocations(ctx, tx, org, app, status); err != nil {
		return nil, err
	}
	if status.RecentFailures, err = diagnosticFailures(ctx, tx, org, app, false); err != nil {
		return status, err
	}
	status.PlacementBlocked, err = readPlacementBlock(ctx, tx, org, app)
	return status, err
}

func readAppRuntimeAllocations(ctx context.Context, tx pgx.Tx, org, app string, status *OrgAppRuntime) error {
	rows, err := tx.Query(ctx, `
SELECT a.allocation_id,a.org_revision_id,
  CASE WHEN a.state='terminating' THEN 'cleanup_pending'
       WHEN a.state IN ('intent','unknown') AND retiring THEN 'release_requested'
       WHEN a.state IN ('intent','unknown') THEN 'booting'
       WHEN retiring THEN 'draining'
       ELSE a.state END,
  a.release_requested_at,count(*) FILTER (WHERE a.state='terminating') OVER (),
  a.weights_downloaded_bytes,a.weights_total_bytes,a.weights_progress_at
FROM app_allocations a
JOIN app_org_revision_state s ON s.org_id=a.org_id AND s.app=a.app
JOIN app_registry g ON g.tenant_id=s.org_id AND g.app=s.app
CROSS JOIN LATERAL (
  SELECT a.release_requested_at IS NOT NULL OR g.state<>'active' OR s.admission_mode='suspended'
     OR a.org_revision_id NOT IN (s.active_revision_id,s.desired_revision_id) AS retiring
) lifecycle
WHERE a.org_id=$1 AND a.app=$2 AND a.org_revision_id IS NOT NULL AND NOT a.orphan
  AND a.state IN ('intent','unknown','running','terminating')
ORDER BY (a.state='terminating') DESC, a.updated_at DESC,a.allocation_id LIMIT $3`, org, app, appRuntimeInstanceLimit+1)
	if err != nil {
		return err
	}
	status.Allocations, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (AppAllocationRuntime, error) {
		var a AppAllocationRuntime
		var downloaded, total *int64
		var at *time.Time
		err := row.Scan(&a.AllocationID, &a.RevisionID, &a.Phase, &a.ReleaseRequestedAt, &status.CleanupPendingAllocations,
			&downloaded, &total, &at)
		if err == nil && downloaded != nil && total != nil && at != nil {
			a.Weights = &WeightProgress{DownloadedBytes: *downloaded, TotalBytes: *total, UpdatedAt: *at}
		}
		if total != nil {
			a.weightBytes = *total
		}
		return a, err
	})
	if err != nil {
		return err
	}
	if len(status.Allocations) > appRuntimeInstanceLimit {
		status.AllocationsTruncated = true
		status.Allocations = status.Allocations[:appRuntimeInstanceLimit]
	}
	return readAllocationStarts(ctx, tx, status.Allocations)
}

// readAllocationStarts times the first few listed allocations' starts. The timelines are
// diagnostics: a failure to read them is logged and leaves them out instead of failing the
// status read, inside a savepoint so the status transaction stays usable.
func readAllocationStarts(ctx context.Context, tx pgx.Tx, allocations []AppAllocationRuntime) error {
	if len(allocations) == 0 {
		return nil
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	starts, err := readStarts(ctx, sp, allocations[:min(len(allocations), maxStatusTimelines)])
	if err != nil {
		slog.Warn("app status: start timelines unavailable", "error", err)
		return sp.Rollback(ctx)
	}
	for i, start := range starts {
		allocations[i].Start = start
	}
	return sp.Commit(ctx)
}

func readStarts(ctx context.Context, tx pgx.Tx, allocations []AppAllocationRuntime) ([]*StartTimeline, error) {
	if ok, err := hasStartTimelines(ctx, tx); err != nil || !ok {
		return nil, err
	}
	starts := make([]*StartTimeline, len(allocations))
	for i, a := range allocations {
		start, err := readStartTimeline(ctx, tx, a.AllocationID, a.RevisionID, a.weightBytes)
		if err != nil {
			return nil, err
		}
		starts[i] = start
	}
	return starts, nil
}
