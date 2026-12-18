// Package appdir is the durable black-box app directory (ADR-057). Postgres is the only
// authority; gateways and agents are restartable members fenced by per-join epochs.
// The database clock is the only time source, so node clock skew cannot change outcomes.
package appdir

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/semaphoreinf/platform/pkg/pgpool"
)

var (
	// ErrFenced means the caller's epoch is stale or its lease lapsed. The caller must stop
	// acting on directory state and rejoin; it can never revive the old incarnation.
	ErrFenced = errors.New("appdir: member fenced (stale epoch or lapsed lease)")
	// ErrNoCapacity means no live, ready replica of this exact spec has a free slot.
	ErrNoCapacity = errors.New("appdir: no replica capacity")
	// ErrUnavailable means the directory or runtime could not be reached; retrying is safe.
	ErrUnavailable = errors.New("appdir: unavailable")
	// ErrStateConflict means a replica transition's precondition no longer holds.
	ErrStateConflict = errors.New("appdir: replica state conflict")
)

const (
	KindAgent   = "agent"
	KindGateway = "gateway"
	// KindHost manages capacity, never an application's replica/session identity.
	KindHost = "host"
)

// Member is one process incarnation. Every write is conditional on ID+Epoch being live.
type Member struct {
	ID    string
	Kind  string
	Epoch int64
	TTL   time.Duration
}

// Replica is an agent-owned allocation as recorded in the directory.
type Replica struct {
	ID, App, SpecSHA256, Endpoint, State string
	// ICEAddress is the worker host:port (UDP) a WebRTC replica advertises, or empty.
	ICEAddress     string
	Capacity, Held int
	Generation     int64
	Current        bool
}

// Admission is a pinned session grant.
type Admission struct {
	SessionID, TenantID, App, ReplicaID, Endpoint string
	Generation                                    int64
	// IngressIdentity, when set, is the only worker identity the gateway may dial.
	IngressIdentity string
	// ICEAddress is the advertised WebRTC ICE address of the replica, the only relay peer.
	ICEAddress string
}

// Usage is one exactly-once metered session.
type Usage struct {
	SessionID, TenantID, App, ReplicaID, Reason string
	StartedAt, EndedAt                          time.Time
	SessionMinutes                              float64
}

// SweepResult counts sessions ended and replicas fenced by one sweep.
type SweepResult struct{ GatewayLost, ReplicaLost, ReplicasLost int }

// Store wraps the shared pool. It holds no directory state of its own.
type Store struct {
	pool *pgxpool.Pool
	// liveness, when set, serves only lease renewal, so a renewal never queues behind
	// admissions on a busy pool and the member never fences itself under load (plan 25 D3,
	// P4). Nil uses pool.
	liveness *pgxpool.Pool
	// admission holds the per-transaction admission time limits (plan 25 D2).
	admission         AdmissionTimeouts
	functionAdmission bool
	// startGuard bounds identical start-up failures per revision (ADR-144); nil is the default.
	startGuard *StartGuardPolicy
	// placementCUDA holds the GPU placements' driver facts for the deploy preflight (ADR-145).
	placementCUDA []PlacementCUDA
	// memberGrace is how long past its lease a member stays alive when renewal could not
	// reach the database (hardening 2026-12-17): renewal revives such a lease and no sweep
	// ends its sessions until the grace is over. Every member of one directory must use the
	// same value. Zero is the old rule: a lapsed lease never revives.
	memberGrace time.Duration
}

// SetMemberOutageGrace sets the database-outage grace (SEMA_GATEWAY_DB_OUTAGE_GRACE). Call it
// before the store is shared.
func (s *Store) SetMemberOutageGrace(grace time.Duration) { s.memberGrace = max(grace, 0) }

// MemberOutageGrace is the database-outage grace in force.
func (s *Store) MemberOutageGrace() time.Duration { return s.memberGrace }

// livenessConns is the dedicated lease-renewal pool size: one renewal at a time, plus one
// spare while a broken connection is replaced.
const livenessConns = RenewalPoolMaxConns

// RenewalPoolMaxConns is the dedicated renewal pool's limit in the D6 connection budget.
const RenewalPoolMaxConns = 2

// Open connects and pings. It also prepares the small lease-renewal pool, which connects
// only when a member first renews.
func Open(ctx context.Context, dsn string) (*Store, error) {
	pool, err := pgpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("appdir: open pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("appdir: ping: %w", err)
	}
	liveness, err := pgpool.NewSized(ctx, dsn, livenessConns)
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("appdir: open liveness pool: %w", err)
	}
	return &Store{pool: pool, liveness: liveness}, nil
}

// Ping checks that the database answers (the API's /readyz).
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Close releases the pools.
func (s *Store) Close() {
	s.pool.Close()
	if s.liveness != nil {
		s.liveness.Close()
	}
}

// renewalPool is the pool lease renewal uses.
func (s *Store) renewalPool() *pgxpool.Pool {
	if s.liveness != nil {
		return s.liveness
	}
	return s.pool
}

// Migrate applies checked-in schema and idempotent backfill statements. Statements end
// with ';' at line end and never contain ';' or '--' inside literals.
func (s *Store) Migrate(ctx context.Context, paths ...string) error {
	for _, path := range paths {
		if err := s.migrateOne(ctx, path); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) migrateOne(ctx context.Context, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("appdir: read migration: %w", err)
	}
	statements, err := splitMigration(string(data))
	if err != nil {
		return err
	}
	for _, stmt := range statements {
		if _, err := s.pool.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("appdir: migrate: %w", err)
		}
	}
	return nil
}

// splitMigration cuts a migration into statements at lines ending in ";". A dollar-quoted body
// ($$ … $$) spanning several lines stays one statement, so a function can be written readably.
// "--" starts a comment outside such a body; inside one the line is kept as written.
func splitMigration(text string) ([]string, error) {
	var out []string
	var stmt strings.Builder
	inBody := false
	for _, line := range strings.Split(text, "\n") {
		if !inBody {
			if i := strings.Index(line, "--"); i >= 0 {
				line = line[:i]
			}
			if strings.TrimSpace(line) == "" {
				continue
			}
		}
		if strings.Count(line, "$$")%2 == 1 {
			inBody = !inBody
		}
		stmt.WriteString(line)
		stmt.WriteString("\n")
		if !inBody && strings.HasSuffix(strings.TrimSpace(line), ";") {
			out = append(out, stmt.String())
			stmt.Reset()
		}
	}
	if inBody || strings.TrimSpace(stmt.String()) != "" {
		return nil, errors.New("appdir: migration has an unterminated statement")
	}
	return out, nil
}

func secs(d time.Duration) float64 { return d.Seconds() }

// Join starts a new incarnation. Inside the same transaction it settles everything the previous
// incarnation still held, so open sessions always belong to the current epoch.
func (s *Store) Join(ctx context.Context, kind, id, address string, ttl time.Duration) (Member, error) {
	if (kind != KindAgent && kind != KindGateway && kind != KindController && kind != KindHost) || id == "" || ttl <= 0 {
		return Member{}, errors.New("appdir: invalid member")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Member{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	m, err := joinTx(ctx, tx, kind, id, address, ttl)
	if err != nil {
		return Member{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Member{}, err
	}
	return m, nil
}

// joinTx starts the new incarnation inside the caller's transaction, after its own checks.
func joinTx(ctx context.Context, tx pgx.Tx, kind, id, address string, ttl time.Duration) (Member, error) {
	var oldKind string
	err := tx.QueryRow(ctx, `SELECT kind FROM app_members WHERE member_id=$1 FOR UPDATE`, id).Scan(&oldKind)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return Member{}, err
	case oldKind != kind:
		return Member{}, errors.New("appdir: member id registered with another kind")
	case kind == KindGateway:
		if _, err := settleGatewaySessions(ctx, tx, "gateway_lost", `s.gateway_id=$2 AND s.detached_until IS NULL AND NOT `+unclaimedAttachment, id); err != nil {
			return Member{}, err
		}
	case kind == KindAgent:
		if _, _, err := settleAgentReplicas(ctx, tx, `r.agent_id=$1`, id); err != nil {
			return Member{}, err
		}
	}
	// A controller holds no sessions or replicas; its allocations live on in the ledger and the
	// new incarnation reconciles them (ADR-059).
	var epoch int64
	err = tx.QueryRow(ctx, `
INSERT INTO app_members (member_id, kind, epoch, address, renewed_at, expires_at)
VALUES ($1, $2, 1, $3, now(), now() + make_interval(secs => $4::float8))
ON CONFLICT (member_id) DO UPDATE
SET epoch = app_members.epoch + 1, address = EXCLUDED.address,
    renewed_at = now(), expires_at = now() + make_interval(secs => $4::float8)
RETURNING epoch`, id, kind, address, secs(ttl)).Scan(&epoch)
	if err != nil {
		return Member{}, err
	}
	return Member{ID: id, Kind: kind, Epoch: epoch, TTL: ttl}, nil
}

// Renew extends a live lease. A lease that lapsed revives only within the outage grace (the
// database was unreachable, and no sweep has ended its sessions); otherwise the caller must
// rejoin.
func (s *Store) Renew(ctx context.Context, m Member) error {
	tag, err := s.renewalPool().Exec(ctx, `
UPDATE app_members SET renewed_at = now(), expires_at = now() + make_interval(secs => $3::float8)
WHERE member_id=$1 AND epoch=$2 AND expires_at > now() - make_interval(secs => $4::float8)`, m.ID, m.Epoch, secs(m.TTL), s.memberGrace.Seconds())
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrFenced
	}
	return nil
}

// live locks the member row against a concurrent rejoin or leave and checks epoch and lease.
// FOR KEY SHARE conflicts with their FOR UPDATE but not with lease renewal, which only extends
// the lease (plan 25 D3: renewal must never queue behind admissions).
func live(ctx context.Context, tx pgx.Tx, m Member) error {
	var ok bool
	err := tx.QueryRow(ctx, `
SELECT epoch=$2 AND expires_at > now() FROM app_members WHERE member_id=$1 FOR KEY SHARE`, m.ID, m.Epoch).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !ok) {
		return ErrFenced
	}
	return err
}

func (s *Store) inTx(ctx context.Context, m Member, fn func(pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := live(ctx, tx, m); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Leave expires the member's lease now and sweeps, so a clean stop settles immediately. It
// locks the row FOR UPDATE first, so it waits for the member's in-flight transactions, which
// hold FOR KEY SHARE and would not otherwise block a non-key update.
func (s *Store) Leave(ctx context.Context, m Member) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT 1 FROM app_members WHERE member_id=$1 AND epoch=$2 FOR UPDATE`, m.ID, m.Epoch); err != nil {
		return err
	}
	// A clean stop expires the lease past the outage grace, so it settles now and a renewal
	// still in flight cannot revive it.
	if _, err := tx.Exec(ctx, `
UPDATE app_members SET expires_at = now() - make_interval(secs => $3::float8) - interval '1 millisecond'
WHERE member_id=$1 AND epoch=$2 AND expires_at > now() - make_interval(secs => $3::float8)`, m.ID, m.Epoch, s.memberGrace.Seconds()); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	_, err = s.Sweep(ctx)
	return err
}
