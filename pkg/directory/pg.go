package directory

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/semaphoreinf/platform/pkg/pgpool"
)

// PgLedger implements Ledger backed by Postgres (ADR-005: the ONLY authority; schema in
// infra/migrations/0001_sessions_init.sql).
//
// Design rules:
//   - Timestamps are caller-provided (same contract as MemLedger) so BOTH implementations
//     satisfy identical semantics under testLedgerSemantics — no silent clock drift between
//     simulation and production (plan 05 §2).
//   - The CAS is a guarded INSERT ... WHERE NOT EXISTS (lease_epoch > expected) with a
//     PRIMARY KEY (session_id, lease_epoch): concurrent winners are rejected by the engine,
//     not by application expectations (I1 under contention).
//   - FAIL-CLOSED on Postgres quorum loss: PostgreSQL semantics surface lost elections as an
//     error for writes (plan 06 F18) — clients/agents retry with re-read Current.
//
// Activate provisions managed sessions, capacity and epoch 1 atomically. Legacy callers must
// provision sessions before TryBump; TryBump cannot change managed ownership independently.
type PgLedger struct {
	pool *pgxpool.Pool
	ttl  time.Duration
}

// NewPgLedger opens + pings a pool against dsn.
func NewPgLedger(ctx context.Context, dsn string, ttl time.Duration) (*PgLedger, error) {
	pool, err := pgpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if err = pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return &PgLedger{pool: pool, ttl: ttl}, nil
}

// Close releases the pool.
func (p *PgLedger) Close() { p.pool.Close() }

const insertEpochSQL = `
INSERT INTO session_epochs
    (session_id, lease_epoch, owner_agent, owner_runner, reason, leased_at, expires_at)
SELECT $1, $2::bigint + 1, $3, $4, $5, $6::timestamptz, $6::timestamptz + make_interval(secs => $7::float8)
WHERE COALESCE((SELECT MAX(lease_epoch) FROM session_epochs WHERE session_id = $1), 0) = $2::bigint
RETURNING lease_epoch, owner_agent, owner_runner, reason, leased_at, expires_at
`

// heartbeatSQL extends the LIVE epoch only, owner-matched, and only while non-lapsed.
const heartbeatSQL = `
UPDATE session_epochs
SET expires_at = $4::timestamptz + make_interval(secs => $5::float8)
WHERE session_id = $1
  AND owner_runner = $2
  AND lease_epoch = (SELECT MAX(lease_epoch) FROM session_epochs WHERE session_id = $1)
  AND expires_at > $3::timestamptz
  AND EXISTS (SELECT 1 FROM sessions s WHERE s.id=session_epochs.session_id AND s.status NOT IN ('CLOSED','LOST','EXPIRED'))
`

const currentSQL = `
SELECT lease_epoch, owner_agent, owner_runner, reason, leased_at, expires_at
FROM session_epochs
WHERE session_id = $1
ORDER BY lease_epoch DESC
LIMIT 1
`

const sweepSQL = `
SELECT e.session_id, e.lease_epoch, e.owner_agent, e.owner_runner, e.reason, e.leased_at, e.expires_at
FROM session_epochs e
WHERE e.lease_epoch = (SELECT MAX(lease_epoch) FROM session_epochs m WHERE m.session_id = e.session_id)
  AND e.expires_at <= $1::timestamptz
`

// TryBump implements the guarded CAS insert; a lost race yields *StaleEpochError carrying the
// diverged current epoch. FK violations (missing sessions row) map honestly to ErrUnknownSession.
func (p *PgLedger) TryBump(ctx context.Context, sessionID string, expectedEpoch uint64, reason EpochReason, ownerAgent, ownerRunner string, now time.Time) (Epoch, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return Epoch{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var managed bool
	err = tx.QueryRow(ctx, `SELECT activation_request IS NOT NULL FROM sessions WHERE id=$1 FOR UPDATE`, sessionID).Scan(&managed)
	if errors.Is(err, pgx.ErrNoRows) {
		return Epoch{}, ErrUnknownSession
	}
	if err != nil {
		return Epoch{}, err
	}
	if managed {
		return Epoch{}, ErrManagedActivation
	}
	var (
		epoch     int64
		oA, oR, r string
		leasedAt  time.Time
		expiresAt time.Time
	)
	err = tx.QueryRow(ctx, insertEpochSQL,
		sessionID, expectedEpoch, ownerAgent, ownerRunner, string(reason), now, p.ttl.Seconds(),
	).Scan(&epoch, &oA, &oR, &r, &leasedAt, &expiresAt)

	switch {
	case err == nil:
		if err := tx.Commit(ctx); err != nil {
			return Epoch{}, err
		}
		return Epoch{
			SessionID:   sessionID,
			Epoch:       uint64(epoch),
			OwnerAgent:  oA,
			OwnerRunner: oR,
			Reason:      EpochReason(r),
			LeasedAt:    leasedAt,
			ExpiresAt:   expiresAt,
		}, nil
	case errors.Is(err, pgx.ErrNoRows) || isUniqueViolation(err):
		// No row inserted ⇒ snapshots saw an epoch > expected. Read Current to build the
		// diagnosable divergence (or surface unknown-session if the row vanished).
		_ = tx.Rollback(ctx)
		cur, cerr := p.Current(ctx, sessionID)
		if cerr != nil {
			return Epoch{}, cerr
		}
		return Epoch{}, &StaleEpochError{SessionID: sessionID, Expected: expectedEpoch, Current: cur.Epoch}
	default:
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" { // foreign_key_violation
			return Epoch{}, ErrUnknownSession
		}
		return Epoch{}, err
	}
}

// Heartbeat matches owner + liveness exactly like MemLedger; 0 rows updated triggers the
// disambiguation path (unknown / not-owner / expired) so failure modes stay reason-coded.
func (p *PgLedger) Heartbeat(ctx context.Context, sessionID, ownerRunner string, now time.Time) error {
	tag, err := p.pool.Exec(ctx, heartbeatSQL, sessionID, ownerRunner, now, now, p.ttl.Seconds())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		return nil
	}

	cur, cerr := p.Current(ctx, sessionID)
	switch {
	case cerr != nil:
		return cerr
	case cur.OwnerRunner != ownerRunner:
		return ErrNotOwner
	case !now.Before(cur.ExpiresAt):
		return &StaleEpochError{SessionID: sessionID, Expected: cur.Epoch, Current: cur.Epoch}
	default:
		// Unreachable in sane states; be loud rather than silently claim health.
		return errors.New("directory: heartbeat no-op in unexpected state: " + cur.String())
	}
}

// Current returns the live (max lease_epoch) ownership generation.
func (p *PgLedger) Current(ctx context.Context, sessionID string) (Epoch, error) {
	return p.scanEpoch(ctx, currentSQL, sessionID)
}

// SweepExpired returns lapsed LIVE epochs (historical epochs are never returned — they are
// fencing history, not owners, per plan 06/F9 doctrine).
func (p *PgLedger) SweepExpired(ctx context.Context, now time.Time) ([]Epoch, error) {
	rows, err := p.pool.Query(ctx, sweepSQL, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Epoch
	for rows.Next() {
		var (
			e         Epoch
			leaseEp   int64
			oA, oR, r string
			leasedAt  time.Time
			expiresAt time.Time
		)
		if err := rows.Scan(&e.SessionID, &leaseEp, &oA, &oR, &r, &leasedAt, &expiresAt); err != nil {
			return nil, err
		}
		e.Epoch = uint64(leaseEp)
		e.OwnerAgent, e.OwnerRunner, e.Reason = oA, oR, EpochReason(r)
		e.LeasedAt, e.ExpiresAt = leasedAt, expiresAt
		out = append(out, e)
	}
	return out, rows.Err()
}

func (p *PgLedger) scanEpoch(ctx context.Context, sql string, sessionID string) (Epoch, error) {
	var (
		epoch     int64
		e         Epoch
		oA, oR, r string
		leasedAt  time.Time
		expiresAt time.Time
	)
	err := p.pool.QueryRow(ctx, sql, sessionID).Scan(&epoch, &oA, &oR, &r, &leasedAt, &expiresAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Epoch{}, ErrUnknownSession
		}
		return Epoch{}, err
	}
	e = Epoch{
		SessionID:   sessionID,
		Epoch:       uint64(epoch),
		OwnerAgent:  oA,
		OwnerRunner: oR,
		Reason:      EpochReason(r),
		LeasedAt:    leasedAt,
		ExpiresAt:   expiresAt,
	}
	return e, nil
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
