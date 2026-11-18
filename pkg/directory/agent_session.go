package directory

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// AgentSession scopes the trusted lease-confirmation RPC to one authenticated agent.
func (p *PgLedger) AgentSession(ctx context.Context, agentID, id string) (ManagedSession, error) {
	var tenant string
	err := p.pool.QueryRow(ctx, `SELECT tenant_id FROM sessions WHERE id=$1 AND activation_request->>'OwnerAgent'=$2`, id, agentID).Scan(&tenant)
	if errors.Is(err, pgx.ErrNoRows) {
		return ManagedSession{}, ErrUnknownSession
	}
	if err != nil {
		return ManagedSession{}, err
	}
	return p.ManagedSession(ctx, tenant, id)
}
