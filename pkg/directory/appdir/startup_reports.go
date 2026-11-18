package appdir

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

type StartupFailure struct {
	ReplicaID string                  `json:"replica_id"`
	Phase     appcontrol.StartupPhase `json:"phase"`
	Reason    string                  `json:"reason"`
	FailedAt  time.Time               `json:"failed_at"`
}

type StartupFailureLog struct {
	StartupFailure
	Tail string `json:"tail"`
}

// StartupFailureWrite is an agent's terminal startup report: the last phase, a safe reason
// code and a bounded output tail. The directory stores it with the failed state.
type StartupFailureWrite struct {
	Phase  appcontrol.StartupPhase `json:"phase"`
	Reason string                  `json:"reason"`
	Tail   string                  `json:"tail,omitempty"`
}

const ownedStartingReplica = `replica_id=$1 AND agent_id=$2 AND agent_epoch=$3 AND app=$4
AND state='starting' AND org_revision_id IS NOT NULL`

func (d LocalRolloutDirectory) RecordStartupPhase(ctx context.Context, m Member, id string, phase appcontrol.StartupPhase) error {
	return d.inTx(ctx, m, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE app_replicas SET org_start_phase=$5,updated_at=now() WHERE `+ownedStartingReplica,
			id, m.ID, m.Epoch, d.App, phase)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrStateConflict
		}
		return err
	})
}

// Persist the terminal state and its report together before allowing runtime cleanup.
func (d LocalRolloutDirectory) RecordStartupFailure(ctx context.Context, m Member, id string, report StartupFailureWrite) error {
	return d.inTx(ctx, m, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE app_replicas SET state='failed',org_start_failed=true,updated_at=now(),
 org_start_phase=COALESCE(NULLIF($5,''),org_start_phase,'spec_validation'),
 org_start_reason=$6,org_start_failed_at=clock_timestamp(),org_start_tail=NULLIF($7,'')
WHERE `+ownedStartingReplica, id, m.ID, m.Epoch, d.App, report.Phase, report.Reason, boundedReplicaLog(report.Tail))
		if err == nil && tag.RowsAffected() != 1 {
			return ErrStateConflict
		}
		return err
	})
}

func readStartupFailure(ctx context.Context, tx pgx.Tx, org, app, revision string, withTail bool) (StartupFailureLog, error) {
	var result StartupFailureLog
	err := tx.QueryRow(ctx, `
SELECT r.replica_id,r.org_start_phase,r.org_start_reason,r.org_start_failed_at,
       CASE WHEN $4 THEN COALESCE(r.org_start_tail,'') ELSE '' END
FROM app_replicas r JOIN app_org_revisions v ON v.revision_id=r.org_revision_id AND v.app=r.app
WHERE v.org_id=$1 AND v.app=$2 AND v.revision_id=$3 AND r.org_start_failed_at IS NOT NULL
ORDER BY r.org_start_failed_at DESC,r.replica_id DESC LIMIT 1`, org, app, revision, withTail).
		Scan(&result.ReplicaID, &result.Phase, &result.Reason, &result.FailedAt, &result.Tail)
	if errors.Is(err, pgx.ErrNoRows) {
		return StartupFailureLog{}, ErrNotFound
	}
	return result, err
}

func startupFailureMetadata(ctx context.Context, tx pgx.Tx, org, app, revision string) (*StartupFailure, error) {
	report, err := readStartupFailure(ctx, tx, org, app, revision, false)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &report.StartupFailure, nil
}

// OrgRevisionStartupLog exposes output only to callers with the existing app-log permission.
func (s *Store) OrgRevisionStartupLog(ctx context.Context, token, org, app, revision string) (StartupFailureLog, error) {
	var result StartupFailureLog
	err := s.orgTx(ctx, token, org, OrgReadLogs, false, func(tx pgx.Tx, actor orgActor) error {
		app, err := actor.scopedApp(app)
		if err != nil {
			return err
		}
		result, err = readStartupFailure(ctx, tx, org, app, revision, true)
		return err
	})
	return result, err
}
