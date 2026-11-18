package appdir

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// WorkerRelease is the durable receipt for an operator's graceful release request.
type WorkerRelease struct {
	Allocation  string    `json:"allocation_id"`
	RequestedAt time.Time `json:"release_requested_at"`
}

// RequestPreparedWorkerRelease stops new admissions without ending held sessions.
// The controller later invokes provider termination after the worker drains.
func (s *Store) RequestPreparedWorkerRelease(ctx context.Context, id string) (WorkerRelease, error) {
	receipt := WorkerRelease{Allocation: id}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return receipt, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var org, state string
	var requestedAt *time.Time
	// Match the org-to-allocation ordering of worker enrollment. The audit FK
	// also needs the organization row, so lock it before changing replicas.
	err = tx.QueryRow(ctx, `
SELECT o.org_id FROM app_allocations a JOIN app_organizations o ON o.org_id=a.org_id
WHERE a.allocation_id=$1 AND a.org_revision_id IS NOT NULL AND NOT a.orphan
FOR SHARE OF o`, id).Scan(&org)
	if errors.Is(err, pgx.ErrNoRows) {
		return receipt, ErrNotFound
	}
	if err != nil {
		return receipt, err
	}
	if err := tx.QueryRow(ctx, `
SELECT state,release_requested_at FROM app_allocations
WHERE allocation_id=$1 AND org_id=$2 FOR UPDATE`, id, org).Scan(&state, &requestedAt); err != nil {
		return receipt, err
	}
	if requestedAt != nil {
		receipt.RequestedAt = *requestedAt
		return receipt, nil
	}
	if state != AllocRunning && state != AllocIntent && state != AllocUnknown {
		return receipt, ErrStateConflict
	}
	if err := tx.QueryRow(ctx, `
UPDATE app_allocations SET release_requested_at=clock_timestamp(),release_reason=$2,updated_at=now()
WHERE allocation_id=$1 RETURNING release_requested_at`, id, ReleaseOperator).Scan(&receipt.RequestedAt); err != nil {
		return receipt, err
	}
	// Admission and promotion both lock replica rows. The same transaction makes every
	// routable replica ineligible, including one with spare slots and a pinned session.
	if _, err := tx.Exec(ctx, `
UPDATE app_replicas SET state=CASE WHEN held=0 THEN 'retiring' ELSE 'draining' END,updated_at=now()
WHERE agent_id=$1 AND org_revision_id IS NOT NULL AND state IN ('starting','ready','draining','recycling')`, id); err != nil {
		return receipt, err
	}
	if err := auditOrg(ctx, tx, org, orgActor{kind: "operator", id: "platform-admin"}, "worker.release_requested", id); err != nil {
		return receipt, err
	}
	return receipt, tx.Commit(ctx)
}
