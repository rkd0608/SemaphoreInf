package directory

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ManagedSession is a tenant-scoped lifecycle view, not permission to start execution.
type ManagedSession struct {
	Intent ActivationIntent
	Status string
}

func (p *PgLedger) ManagedSession(ctx context.Context, tenant, id string) (ManagedSession, error) {
	var request, receipt []byte
	var session ManagedSession
	err := p.pool.QueryRow(ctx, `SELECT activation_request,activation_receipt,status FROM sessions WHERE id=$1 AND tenant_id=$2 AND activation_request IS NOT NULL`, id, tenant).Scan(&request, &receipt, &session.Status)
	if errors.Is(err, pgx.ErrNoRows) {
		return session, ErrUnknownSession
	}
	if err != nil {
		return session, err
	}
	if err = json.Unmarshal(request, &session.Intent.Request); err != nil {
		return session, err
	}
	err = json.Unmarshal(receipt, &session.Intent.Receipt)
	return session, err
}

// RequestClose records cancellation before agent stop. It never frees capacity itself.
func (p *PgLedger) RequestClose(ctx context.Context, tenant, id string) error {
	tag, err := p.pool.Exec(ctx, `UPDATE sessions SET status=CASE WHEN status='CLOSED' THEN status ELSE 'DRAINING' END WHERE id=$1 AND tenant_id=$2 AND activation_request IS NOT NULL`, id, tenant)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrUnknownSession
	}
	return nil
}

// ManagedSessions is the trusted-agent reconciliation feed, including active and closing work.
func (p *PgLedger) ManagedSessions(ctx context.Context, agentID string) ([]ManagedSession, error) {
	rows, err := p.pool.Query(ctx, `SELECT activation_request,activation_receipt,status FROM sessions WHERE activation_request->>'OwnerAgent'=$1 AND status IN ('RESERVED','ACTIVE','RECOVERING','DRAINING') ORDER BY id`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ManagedSession
	for rows.Next() {
		var request, receipt []byte
		var session ManagedSession
		if err = rows.Scan(&request, &receipt, &session.Status); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(request, &session.Intent.Request); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(receipt, &session.Intent.Receipt); err != nil {
			return nil, err
		}
		out = append(out, session)
	}
	return out, rows.Err()
}
