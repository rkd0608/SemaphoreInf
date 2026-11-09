package appdir

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"

	"github.com/jackc/pgx/v5"
)

// Admit pins a new session to a live, ready replica of exactly this spec with a free slot.
// The pick, the held increment and the session row commit together or not at all.
func (s *Store) Admit(ctx context.Context, m Member, tenant, app, specSHA256 string) (Admission, error) {
	if m.Kind != KindGateway || tenant == "" || app == "" || specSHA256 == "" {
		return Admission{}, errors.New("appdir: invalid admission")
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return Admission{}, err
	}
	a := Admission{SessionID: hex.EncodeToString(id[:]), TenantID: tenant, App: app}
	err := s.inTx(ctx, m, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
SELECT r.replica_id, r.endpoint, r.generation
FROM app_replicas r
JOIN app_members ag ON ag.member_id = r.agent_id AND ag.epoch = r.agent_epoch AND ag.expires_at > now()
WHERE r.app=$1 AND r.spec_sha256=$2 AND r.state='ready' AND r.held < r.capacity
ORDER BY r.held, r.replica_id
LIMIT 1
FOR UPDATE OF r SKIP LOCKED`, app, specSHA256).Scan(&a.ReplicaID, &a.Endpoint, &a.Generation)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoCapacity
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE app_replicas SET held = held + 1, updated_at=now() WHERE replica_id=$1`, a.ReplicaID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
INSERT INTO app_sessions (session_id, tenant_id, app, replica_id, generation, gateway_id, gateway_epoch, state, admitted_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,'admitted',now())`,
			a.SessionID, tenant, app, a.ReplicaID, a.Generation, m.ID, m.Epoch)
		return err
	})
	if err != nil {
		return Admission{}, err
	}
	return a, nil
}

// Connected starts the usage clock once both client and upstream handshakes succeeded.
func (s *Store) Connected(ctx context.Context, m Member, sessionID string) error {
	return s.inTx(ctx, m, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE app_sessions SET state='connected', started_at=now()
WHERE session_id=$1 AND gateway_id=$2 AND gateway_epoch=$3 AND state='admitted'`, sessionID, m.ID, m.Epoch)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrFenced
		}
		return nil
	})
}

// Release ends a session exactly once: usage row, held decrement and, when the upstream was
// touched and the app restarts after each session, draining the replica. A session already
// ended by a sweep returns nil without a second usage row.
func (s *Store) Release(ctx context.Context, m Member, sessionID, reason string, touched bool) error {
	if reason == "" {
		return errors.New("appdir: release reason required")
	}
	return s.inTx(ctx, m, func(tx pgx.Tx) error {
		var state, replica string
		err := tx.QueryRow(ctx, `
SELECT state, replica_id FROM app_sessions
WHERE session_id=$1 AND gateway_id=$2 AND gateway_epoch=$3 FOR UPDATE`, sessionID, m.ID, m.Epoch).Scan(&state, &replica)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrFenced
		}
		if err != nil || state == "ended" {
			return err
		}
		if _, err := tx.Exec(ctx, `
UPDATE app_sessions SET state='ended', ended_at=GREATEST(now(), COALESCE(started_at, admitted_at)), end_reason=$2
WHERE session_id=$1`, sessionID, reason); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO app_usage (session_id, tenant_id, app, replica_id, started_at, ended_at, session_minutes, reason)
SELECT session_id, tenant_id, app, replica_id, started_at, ended_at,
       EXTRACT(EPOCH FROM (ended_at - started_at)) / 60.0, end_reason
FROM app_sessions WHERE session_id=$1 AND started_at IS NOT NULL
ON CONFLICT (session_id) DO NOTHING`, sessionID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
UPDATE app_replicas
SET held = held - 1, updated_at = now(),
    state = CASE WHEN $2 AND restart_after_session AND state='ready' THEN 'draining' ELSE state END
WHERE replica_id=$1 AND state NOT IN ('lost','removed')`, replica, touched)
		return err
	})
}

// Ended reports which of the gateway's sessions the directory has already ended (for example
// replica_lost), so the gateway can close those client connections with an explicit reason.
func (s *Store) Ended(ctx context.Context, m Member, sessionIDs []string) (map[string]string, error) {
	out := map[string]string{}
	if len(sessionIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
SELECT session_id, end_reason FROM app_sessions
WHERE gateway_id=$1 AND session_id = ANY($2) AND state='ended'`, m.ID, sessionIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, reason string
		if err := rows.Scan(&id, &reason); err != nil {
			return nil, err
		}
		out[id] = reason
	}
	return out, rows.Err()
}

// UsageRows returns all metered sessions, oldest first (operator and test evidence).
func (s *Store) UsageRows(ctx context.Context) ([]Usage, error) {
	rows, err := s.pool.Query(ctx, `
SELECT session_id, tenant_id, app, replica_id, reason, started_at, ended_at, session_minutes
FROM app_usage ORDER BY started_at, session_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Usage
	for rows.Next() {
		var u Usage
		if err := rows.Scan(&u.SessionID, &u.TenantID, &u.App, &u.ReplicaID, &u.Reason, &u.StartedAt, &u.EndedAt, &u.SessionMinutes); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}
