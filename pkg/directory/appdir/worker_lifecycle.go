package appdir

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// Startup reports and stop confirmation for a prepared worker's own replicas. Every write is
// fenced by the current epoch, so a superseded incarnation cannot change the record.

const ownedPreparedStarting = `replica_id=$1 AND agent_id=$2 AND agent_epoch=$3 AND state='starting' AND org_revision_id IS NOT NULL`

// validStartupReport accepts only the platform's phase and reason codes, never free text.
func validStartupReport(phase appcontrol.StartupPhase, reason string) bool {
	switch {
	case phase == "", phase == appcontrol.StartupSpec, phase == appcontrol.StartupPull, phase == appcontrol.StartupConfigure,
		phase == appcontrol.StartupArtifacts, phase == appcontrol.StartupSecrets, phase == appcontrol.StartupCreate,
		phase == appcontrol.StartupImage, phase == appcontrol.StartupMount, phase == appcontrol.StartupApplication,
		phase == appcontrol.StartupWarmup, phase == appcontrol.StartupCache, appcontrol.ValidEnginePhase(phase):
	default:
		return false
	}
	switch reason {
	case "", "checkpoint_failed", "process_exited", "startup_timeout", "startup_cancelled", "phase_failed":
		return true
	}
	return false
}

func (d PreparedWorkerDirectory) RecordStartupPhase(ctx context.Context, m Member, id string, phase appcontrol.StartupPhase) error {
	if phase == "" || !validStartupReport(phase, "") {
		return ErrStateConflict
	}
	return d.inTx(ctx, m, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE app_replicas SET org_start_phase=$4,updated_at=now() WHERE `+ownedPreparedStarting,
			id, m.ID, m.Epoch, phase)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrStateConflict
		}
		return err
	})
}

// RecordStartupFailure stores the terminal state and its report together.
func (d PreparedWorkerDirectory) RecordStartupFailure(ctx context.Context, m Member, id string, report StartupFailureWrite) error {
	if report.Reason == "" || !validStartupReport(report.Phase, report.Reason) {
		return ErrStateConflict
	}
	return d.inTx(ctx, m, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE app_replicas SET state='failed',org_start_failed=true,updated_at=now(),
 org_start_phase=COALESCE(NULLIF($4,''),org_start_phase,'spec_validation'),
 org_start_reason=$5,org_start_failed_at=clock_timestamp(),org_start_tail=NULLIF($6,'')
WHERE `+ownedPreparedStarting, id, m.ID, m.Epoch, report.Phase, report.Reason, boundedReplicaLog(report.Tail))
		if err == nil && tag.RowsAffected() != 1 {
			return ErrStateConflict
		}
		if err != nil {
			return err
		}
		judgeStartGuard(ctx, tx, id, d.startGuardPolicy())
		return nil
	})
}

// judgeStartGuard judges the failed replica's revision at once, so its next claim is already
// refused (ADR-144). It runs in a savepoint: a failed judgement never loses the failure report,
// and the next claim or scaler pass judges again.
func judgeStartGuard(ctx context.Context, tx pgx.Tx, replica string, p StartGuardPolicy) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return
	}
	var revision string
	if err := sp.QueryRow(ctx, `SELECT COALESCE(org_revision_id,'') FROM app_replicas WHERE replica_id=$1`, replica).Scan(&revision); err == nil {
		if _, err := checkStartGuard(ctx, sp, revision, p); err == nil {
			_ = sp.Commit(ctx)
			return
		}
	}
	_ = sp.Rollback(ctx)
}

// Transition records an unreported startup failure instead of dropping its reason.
func (d PreparedWorkerDirectory) Transition(ctx context.Context, m Member, id, from, to string) error {
	switch {
	case from == StateStarting && to == StateFailed:
		return d.RecordStartupFailure(ctx, m, id, StartupFailureWrite{Reason: "phase_failed"})
	case from == StateRecycling && to == StateFailed:
		// An unreported recycle failure still keeps a reason and the step reached (ADR-067).
		return d.RecordRecycleFailure(ctx, m, id, RecycleFailureWrite{Reason: "recycle_failed"})
	}
	return d.Store.Transition(ctx, m, id, from, to)
}

// BeginRetirement makes a no-longer-current, empty replica non-admittable before the worker
// stops it. The slot stays reserved until ConfirmStopped.
func (d PreparedWorkerDirectory) BeginRetirement(ctx context.Context, m Member, id string) error {
	return d.inTx(ctx, m, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE app_replicas r SET state='retiring',updated_at=now()
WHERE r.replica_id=$1 AND r.agent_id=$2 AND r.agent_epoch=$3 AND r.org_revision_id IS NOT NULL
 AND r.held=0 AND r.state IN ('starting','ready','draining','recycling')
 AND NOT COALESCE((
  SELECT a.state='running' AND NOT a.orphan AND a.release_requested_at IS NULL
     AND g.state='active' AND s.admission_mode<>'suspended'
     AND r.org_revision_id=a.org_revision_id AND r.org_revision_id IN (s.active_revision_id,s.desired_revision_id)
  FROM app_allocations a
  JOIN app_registry g ON g.app=r.app AND g.tenant_id=a.org_id
  JOIN app_org_revision_state s ON s.org_id=a.org_id AND s.app=r.app
  WHERE a.allocation_id=r.agent_id), false)`, id, m.ID, m.Epoch)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrStateConflict
		}
		return err
	})
}

// ConfirmStopped records only replicas this epoch has closed, settling their sessions first.
func (d PreparedWorkerDirectory) ConfirmStopped(ctx context.Context, m Member, ids []string) error {
	return d.inTx(ctx, m, func(tx pgx.Tx) error {
		if _, _, err := settleAgentReplicas(ctx, tx, `r.agent_id=$1 AND r.agent_epoch=$2
 AND r.org_revision_id IS NOT NULL AND r.replica_id=ANY($3)`, m.ID, m.Epoch, ids); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
UPDATE app_replicas SET state='removed',stop_confirmed=true,updated_at=now()
WHERE agent_id=$1 AND agent_epoch=$2 AND org_revision_id IS NOT NULL AND replica_id=ANY($3) AND state='lost'`, m.ID, m.Epoch, ids)
		return err
	})
}

// ConfirmReaped removes earlier epochs' replicas after the host confirmed its labelled
// containers are gone.
func (d PreparedWorkerDirectory) ConfirmReaped(ctx context.Context, m Member) error {
	return d.inTx(ctx, m, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE app_replicas SET state='removed',stop_confirmed=true,updated_at=now()
WHERE agent_id=$1 AND agent_epoch<$2 AND org_revision_id IS NOT NULL AND state='lost'`, m.ID, m.Epoch)
		return err
	})
}

// PreparedWorkerStatus is the operator view of one prepared allocation's lifecycle. Every
// value is a state, a timestamp, a deadline or a fixed reason code; no provider error text,
// credential or app output is included.
type PreparedWorkerStatus struct {
	Allocation string `json:"allocation_id"`
	// InnerCleanup is confirmed when the worker confirmed stopping every replica it ran, and
	// unobserved when only the provider's outer termination was verified.
	InnerCleanup        string                  `json:"inner_cleanup,omitempty"`
	Organization        string                  `json:"organization"`
	App                 string                  `json:"app"`
	Revision            string                  `json:"revision"`
	Phase               string                  `json:"phase"`
	AllocationState     string                  `json:"allocation_state"`
	AllocationUpdatedAt time.Time               `json:"allocation_updated_at"`
	TerminatingAt       *time.Time              `json:"terminating_at,omitempty"`
	TerminalAt          *time.Time              `json:"terminal_at,omitempty"`
	ReleaseRequestedAt  *time.Time              `json:"release_requested_at,omitempty"`
	ChallengeExpiresAt  *time.Time              `json:"challenge_expires_at,omitempty"`
	CredentialExpiresAt *time.Time              `json:"credential_expires_at,omitempty"`
	ArtifactGrantsAt    *time.Time              `json:"artifact_grants_issued_at,omitempty"`
	ArtifactVerifiedAt  *time.Time              `json:"artifact_verified_at,omitempty"`
	AgentEpoch          *int64                  `json:"agent_epoch,omitempty"`
	VerifiedEpoch       *int64                  `json:"artifact_verified_epoch,omitempty"`
	LeaseExpiresAt      *time.Time              `json:"lease_expires_at,omitempty"`
	LeaseLive           bool                    `json:"lease_live"`
	Replicas            []PreparedReplicaStatus `json:"replicas"`
	// Launch times the allocation's first launch from recorded intent to first admission.
	Launch *AllocationLaunch `json:"launch,omitempty"`
}

type PreparedReplicaStatus struct {
	ID            string     `json:"replica_id"`
	Epoch         int64      `json:"agent_epoch"`
	State         string     `json:"state"`
	Generation    int64      `json:"generation"`
	Held          int        `json:"held"`
	StartupPhase  string     `json:"startup_phase,omitempty"`
	FailureReason string     `json:"failure_reason,omitempty"`
	FailedAt      *time.Time `json:"failed_at,omitempty"`
	UpdatedAt     time.Time  `json:"updated_at"`
	// GatewayPathHealthy means a gateway probed the health path through the mutual TLS
	// route at this generation; only then is the replica admittable.
	GatewayPathHealthy   bool       `json:"gateway_path_healthy"`
	GatewayPathCheckedAt *time.Time `json:"gateway_path_checked_at,omitempty"`
	GatewayPathFailure   string     `json:"gateway_path_failure,omitempty"`
	// NativeProbeVerified means the spec's declared exchange succeeded at this generation.
	NativeProbeVerified bool `json:"native_probe_verified"`
	// Starts times this replica's most recent cold start and recycles, phase by phase.
	Starts []ReplicaStart `json:"starts,omitempty"`
}

// PreparedWorkerStatus is called only by the trusted operator API.
// PreparedWorkerStarts returns every start still in the recent timelines of an allocation's
// replicas at their current epochs (bounded by maxTimelineEvents across the allocation), with
// each recycle's steps. The status keeps only the last maxReportedStarts per replica; a
// benchmark reads all of a lane's recycles here (plan 24 B1).
func (s *Store) PreparedWorkerStarts(ctx context.Context, id string) (map[string][]ReplicaStart, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM app_allocations WHERE allocation_id=$1 AND org_revision_id IS NOT NULL)`, id).Scan(&exists); err != nil {
		return nil, fmt.Errorf("appdir: read allocation: %w", err)
	}
	if !exists {
		return nil, ErrNotFound
	}
	rows, err := s.pool.Query(ctx, `
SELECT replica_id FROM app_replicas WHERE agent_id=$1 AND org_revision_id IS NOT NULL
ORDER BY agent_epoch DESC,updated_at DESC,replica_id LIMIT 16`, id)
	if err != nil {
		return nil, fmt.Errorf("appdir: list allocation replicas: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("appdir: list allocation replicas: %w", err)
	}
	timelines, err := s.replicaTimelines(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]ReplicaStart, len(ids))
	for _, replica := range ids {
		out[replica] = startTimings(timelines[replica])
	}
	return out, nil
}

func (s *Store) PreparedWorkerStatus(ctx context.Context, id string) (PreparedWorkerStatus, error) {
	st := PreparedWorkerStatus{Allocation: id, Replicas: []PreparedReplicaStatus{}}
	var redeemed bool
	err := s.pool.QueryRow(ctx, `
SELECT a.org_id,a.app,a.org_revision_id,a.state,a.updated_at,a.inner_cleanup,a.release_requested_at,
 lifecycle.terminating_at,lifecycle.terminal_at,
 e.challenge_expires_at,e.credential_expires_at,e.artifact_grants_issued_at,e.artifact_verified_at,
 e.agent_epoch,e.artifact_verified_epoch,e.credential_hash IS NOT NULL,
 CASE WHEN m.epoch=e.agent_epoch THEN m.expires_at END,
 COALESCE(m.epoch=e.agent_epoch AND m.expires_at>now(),false)
FROM app_allocations a
LEFT JOIN LATERAL (
 SELECT min(at) FILTER (WHERE name='terminating') AS terminating_at,
        min(at) FILTER (WHERE name IN ('terminated','absent')) AS terminal_at
 FROM app_allocation_timeline WHERE allocation_id=a.allocation_id
   AND a.state IN ('terminating','terminated','absent')
   AND name IN ('terminating','terminated','absent')
) lifecycle ON true
LEFT JOIN app_worker_enrollment e ON e.allocation_id=a.allocation_id AND e.provider_ref=a.provider_ref
LEFT JOIN app_members m ON m.member_id=a.allocation_id
WHERE a.allocation_id=$1 AND a.org_revision_id IS NOT NULL`, id).Scan(
		&st.Organization, &st.App, &st.Revision, &st.AllocationState, &st.AllocationUpdatedAt, &st.InnerCleanup, &st.ReleaseRequestedAt,
		&st.TerminatingAt, &st.TerminalAt,
		&st.ChallengeExpiresAt, &st.CredentialExpiresAt, &st.ArtifactGrantsAt, &st.ArtifactVerifiedAt,
		&st.AgentEpoch, &st.VerifiedEpoch, &redeemed, &st.LeaseExpiresAt, &st.LeaseLive)
	if errors.Is(err, pgx.ErrNoRows) {
		return st, ErrNotFound
	}
	if err != nil {
		return st, err
	}
	rows, err := s.pool.Query(ctx, `
SELECT replica_id,agent_epoch,state,generation,held,COALESCE(org_start_phase,''),COALESCE(org_start_reason,''),
 org_start_failed_at,updated_at,COALESCE(gateway_path_generation=generation,false),gateway_path_checked_at,
 COALESCE(gateway_path_failure,''),COALESCE(native_probe_generation=generation,false)
FROM app_replicas WHERE agent_id=$1 AND org_revision_id IS NOT NULL
ORDER BY agent_epoch DESC,updated_at DESC,replica_id LIMIT 16`, id)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var r PreparedReplicaStatus
		if err := rows.Scan(&r.ID, &r.Epoch, &r.State, &r.Generation, &r.Held, &r.StartupPhase, &r.FailureReason, &r.FailedAt, &r.UpdatedAt,
			&r.GatewayPathHealthy, &r.GatewayPathCheckedAt, &r.GatewayPathFailure, &r.NativeProbeVerified); err != nil {
			return st, err
		}
		st.Replicas = append(st.Replicas, r)
	}
	if err := rows.Err(); err != nil {
		return st, err
	}
	ids := make([]string, len(st.Replicas))
	for i, r := range st.Replicas {
		ids[i] = r.ID
	}
	timelines, err := s.replicaTimelines(ctx, ids)
	if err != nil {
		return st, err
	}
	for i := range st.Replicas {
		st.Replicas[i].Starts = recentStarts(timelines[st.Replicas[i].ID])
	}
	if st.Launch, err = s.allocationLaunch(ctx, id); err != nil {
		return st, err
	}
	st.Phase = preparedPhase(st, redeemed)
	return st, nil
}

// preparedPhase maps the durable rows to the blueprint's lifecycle names.
func preparedPhase(st PreparedWorkerStatus, redeemed bool) string {
	switch st.AllocationState {
	case AllocIntent, AllocUnknown:
		if st.ReleaseRequestedAt != nil {
			return "release_requested"
		}
		return "booting"
	case AllocTerminating:
		return "cleanup_pending"
	case AllocTerminated, AllocAbsent:
		return "stopped"
	case AllocFailed:
		return "failed"
	}
	if st.ReleaseRequestedAt != nil {
		return "draining"
	}
	switch {
	case !redeemed:
		return "enrolling"
	case st.AgentEpoch == nil || !st.LeaseLive:
		return "waiting_for_agent"
	case st.VerifiedEpoch == nil || *st.VerifiedEpoch != *st.AgentEpoch:
		return "verifying_artifacts"
	}
	for _, r := range st.Replicas {
		if r.Epoch != *st.AgentEpoch || r.State == StateLost || r.State == StateRemoved {
			continue
		}
		if r.State == StateReady && r.Held > 0 {
			return "serving"
		}
		if r.State == StateReady && !r.GatewayPathHealthy {
			return "gateway_path_pending"
		}
		return r.State
	}
	return "waiting_for_claim"
}
