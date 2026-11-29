package appdir

import (
	"context"
	"math"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

func validReleaseEvidence(e appcontrol.ReleaseEvidence) bool {
	w := e.Wait
	if len(e.ResidueMiB) > 8 || w.Passes < 1 || w.MemoryPasses < 0 || w.ProcessPasses < 0 ||
		w.MemoryPasses > w.Passes || w.ProcessPasses > w.Passes-w.MemoryPasses ||
		(!w.Accepted && len(e.ResidueMiB) != 0) {
		return false
	}
	for device := range e.ResidueMiB {
		if len(device) == 0 || len(device) > 128 {
			return false
		}
	}
	for _, value := range []float64{w.SampleMs, w.ProcessListMs, w.TotalMs, w.PollMs} {
		if value < 0 || math.IsNaN(value) || math.IsInf(value, 0) {
			return false
		}
	}
	return true
}

func recordReleaseEvidence(ctx context.Context, tx pgx.Tx, m Member, replica string, generation int64, evidence appcontrol.ReleaseEvidence) error {
	if generation < 1 || !validReleaseEvidence(evidence) {
		return ErrStateConflict
	}
	var current int64
	err := tx.QueryRow(ctx, `
SELECT generation FROM app_replicas
WHERE replica_id=$1 AND agent_id=$2 AND agent_epoch=$3 AND state='recycling'
  AND org_revision_id IS NOT NULL AND generation=$4 FOR UPDATE`, replica, m.ID, m.Epoch, generation).Scan(&current)
	if err == pgx.ErrNoRows {
		return ErrStateConflict
	}
	if err != nil {
		return err
	}
	// A retry of the same report is harmless. A different report for that generation refuses.
	var stored bool
	err = tx.QueryRow(ctx, `
INSERT INTO app_replica_timeline (replica_id,agent_epoch,generation,kind,name,release_evidence)
VALUES ($1,$2,$3,'release','device_release',$4)
ON CONFLICT (replica_id,agent_epoch,generation) WHERE kind='release' DO UPDATE
SET release_evidence=app_replica_timeline.release_evidence
WHERE app_replica_timeline.release_evidence=EXCLUDED.release_evidence
RETURNING true`, replica, m.Epoch, generation, evidence).Scan(&stored)
	if err == pgx.ErrNoRows {
		return ErrStateConflict
	}
	return err
}

func (d LocalRolloutDirectory) RecordReleaseEvidence(ctx context.Context, m Member, replica string, generation int64, evidence appcontrol.ReleaseEvidence) error {
	return d.inTx(ctx, m, func(tx pgx.Tx) error { return recordReleaseEvidence(ctx, tx, m, replica, generation, evidence) })
}

func (d PreparedWorkerDirectory) RecordReleaseEvidence(ctx context.Context, m Member, replica string, generation int64, evidence appcontrol.ReleaseEvidence) error {
	return d.inTx(ctx, m, func(tx pgx.Tx) error { return recordReleaseEvidence(ctx, tx, m, replica, generation, evidence) })
}
