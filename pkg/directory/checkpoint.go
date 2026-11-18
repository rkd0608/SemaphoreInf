package directory

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/checkpoint"
)

// CheckCheckpointOwner checks a trusted caller's exact live execution. It is a
// preflight/apply guard, not a replacement for the publication transaction below.
func (p *PgLedger) CheckCheckpointOwner(ctx context.Context, owner checkpoint.Owner) error {
	if owner.Validate() != nil {
		return checkpoint.ErrInvalid
	}
	_, err := checkpointOwner(ctx, p.pool, owner, false)
	return err
}

type checkpointQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func checkpointOwner(ctx context.Context, q checkpointQuerier, o checkpoint.Owner, lock bool) (string, error) {
	query := `SELECT model_revision, status FROM sessions WHERE id=$1 AND tenant_id=$2`
	if lock {
		query += ` FOR UPDATE`
	}
	var model, status string
	if err := q.QueryRow(ctx, query, o.SessionID, o.TenantID).Scan(&model, &status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", checkpoint.ErrFenced
		}
		return "", err
	}
	if status != "ACTIVE" && status != "PAUSED" && status != "RECOVERING" {
		return "", checkpoint.ErrFenced
	}
	var epoch int64
	var agent, runner string
	var expiry, now time.Time
	err := q.QueryRow(ctx, `SELECT lease_epoch, owner_agent, owner_runner, expires_at, clock_timestamp() FROM session_epochs WHERE session_id=$1 ORDER BY lease_epoch DESC LIMIT 1`, o.SessionID).Scan(&epoch, &agent, &runner, &expiry, &now)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", checkpoint.ErrFenced
	}
	if err != nil {
		return "", err
	}
	if uint64(epoch) != o.LeaseEpoch || agent != o.AgentID || runner != o.RunnerID || !now.Before(expiry) {
		return "", checkpoint.ErrFenced
	}
	return model, nil
}

// PublishCheckpoint is the linearization point: this session lock also serializes
// TryBump, ResumeManaged and close/release. A worker cannot replace a checkpoint after
// a newer owner commits. Database wall time, not caller time, checks expiration.
func (p *PgLedger) PublishCheckpoint(ctx context.Context, owner checkpoint.Owner, r checkpoint.Record) error {
	if owner.Validate() != nil || r.Validate() != nil || owner.SessionID != r.Scope.SessionID || owner.TenantID != r.Scope.TenantID || owner.LeaseEpoch != r.Scope.LeaseEpoch {
		return checkpoint.ErrInvalid
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	model, err := checkpointOwner(ctx, tx, owner, true)
	if err != nil {
		return err
	}
	if model != r.Scope.Pins.ModelRevision {
		return checkpoint.ErrIncompatible
	}
	var state, source int64
	err = tx.QueryRow(ctx, `SELECT state_epoch, source_seq FROM session_checkpoints WHERE session_id=$1 ORDER BY state_epoch DESC LIMIT 1`, owner.SessionID).Scan(&state, &source)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err == nil && (r.Scope.StateEpoch <= uint64(state) || r.Scope.SourceSeq < uint64(source)) {
		return checkpoint.ErrStale
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO session_checkpoints(session_id,state_epoch,source_seq,lease_epoch,record) VALUES($1,$2,$3,$4,$5)`, owner.SessionID, int64(r.Scope.StateEpoch), int64(r.Scope.SourceSeq), int64(r.Scope.LeaseEpoch), data)
	if err != nil {
		return err
	}
	// Recheck expiration immediately before commit; no unbounded object I/O inside tx.
	if _, err = checkpointOwner(ctx, tx, owner, false); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// LatestCheckpoints scopes every lookup to current ownership, including tenant. The
// caller checks again after decrypt, and must recheck before applying to an engine.
func (p *PgLedger) LatestCheckpoints(ctx context.Context, owner checkpoint.Owner, limit int) ([]checkpoint.Record, error) {
	if owner.Validate() != nil || limit < 1 || limit > 2 {
		return nil, checkpoint.ErrInvalid
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	model, err := checkpointOwner(ctx, tx, owner, true)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT record FROM session_checkpoints WHERE session_id=$1 ORDER BY state_epoch DESC LIMIT $2`, owner.SessionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []checkpoint.Record
	for rows.Next() {
		var data []byte
		var r checkpoint.Record
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &r); err != nil {
			return nil, err
		}
		if r.Scope.Pins.ModelRevision != model {
			return nil, checkpoint.ErrIncompatible
		}
		records = append(records, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return records, nil
}
