package appdir

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/diagnostics"
)

var (
	ErrUnauthorized = errors.New("appdir: invalid or revoked key")
	ErrNotFound     = errors.New("appdir: app not found")
	ErrForbidden    = errors.New("appdir: app owned by another tenant")
)

// AppRecord is one deployed app. RegistryAuth is ciphertext and never leaves the store
// except to an agent that holds the operator key.
type AppRecord struct {
	App, TenantID, SpecSHA256, State string
	Spec                             json.RawMessage
	Version                          int64
	UpdatedAt                        time.Time
	RegistryAuth                     []byte
	ResolvedImage                    *appspec.ResolvedImage `json:",omitempty"`
	// RuntimeSecrets tells a remote agent that the revision cannot start without its pinned
	// secret versions, so it must load them through its directory instead of starting without.
	RuntimeSecrets bool `json:",omitempty"`
}

func hashKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// CreateTenant ensures the tenant exists and issues a new key. The plaintext is returned once.
func (s *Store) CreateTenant(ctx context.Context, tenant string) (string, error) {
	if tenant == "" || len(tenant) > 64 {
		return "", errors.New("appdir: invalid tenant")
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	key := "sk_" + hex.EncodeToString(raw[:])
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO app_tenants (tenant_id) VALUES ($1) ON CONFLICT DO NOTHING`, tenant); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO app_api_keys (key_hash, tenant_id) VALUES ($1,$2)`, hashKey(key), tenant); err != nil {
		return "", err
	}
	return key, tx.Commit(ctx)
}

// TenantForKey resolves a live key to its tenant.
func (s *Store) TenantForKey(ctx context.Context, key string) (string, error) {
	if len(key) < 16 {
		return "", ErrUnauthorized
	}
	var tenant string
	err := s.pool.QueryRow(ctx, `SELECT tenant_id FROM app_api_keys WHERE key_hash=$1 AND revoked_at IS NULL`, hashKey(key)).Scan(&tenant)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrUnauthorized
	}
	return tenant, err
}

// RevokeKey revokes one of the tenant's keys.
func (s *Store) RevokeKey(ctx context.Context, tenant, key string) error {
	_, err := s.pool.Exec(ctx, `UPDATE app_api_keys SET revoked_at=now() WHERE key_hash=$1 AND tenant_id=$2 AND revoked_at IS NULL`, hashKey(key), tenant)
	return err
}

// Deploy creates or updates the tenant's app. The same digest is a no-op; a new digest bumps
// the version, which agents treat as a rollout. A deleted app is reactivated.
func (s *Store) Deploy(ctx context.Context, tenant, app string, spec json.RawMessage, digest string, registryAuth []byte) (AppRecord, error) {
	if tenant == "" || app == "" || digest == "" || !json.Valid(spec) {
		return AppRecord{}, errors.New("appdir: invalid deployment")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return AppRecord{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rec, err := deployAppTx(ctx, tx, tenant, app, spec, digest, registryAuth)
	if err != nil {
		return AppRecord{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return AppRecord{}, err
	}
	return rec, nil
}

const appColumns = `app, tenant_id, spec, spec_sha256, state, version, updated_at, registry_auth`

// deployAppTx guards name ownership even when two tenants race to create a new app.
func deployAppTx(ctx context.Context, tx pgx.Tx, tenant, app string, spec json.RawMessage, digest string, registryAuth []byte) (AppRecord, error) {
	if err := refuseReservedBuildTarget(ctx, tx, app); err != nil {
		return AppRecord{}, err
	}
	if err := refuseCatalogAppName(ctx, tx, tenant, app); err != nil {
		return AppRecord{}, err
	}
	rec, err := scanApp(tx.QueryRow(ctx, `
INSERT INTO app_registry (app, tenant_id, spec, spec_sha256, version, state, registry_auth)
VALUES ($1,$2,$3,$4,1,'active',$5)
ON CONFLICT (app) DO UPDATE
SET version=app_registry.version + CASE WHEN app_registry.spec_sha256 <> EXCLUDED.spec_sha256 THEN 1 ELSE 0 END,
    spec=EXCLUDED.spec, spec_sha256=EXCLUDED.spec_sha256, state='active',
    registry_auth=EXCLUDED.registry_auth, updated_at=now()
WHERE app_registry.tenant_id=EXCLUDED.tenant_id
RETURNING `+appColumns, app, tenant, spec, digest, registryAuth))
	if errors.Is(err, ErrNotFound) {
		return AppRecord{}, ErrForbidden
	}
	return rec, err
}

func scanApp(row pgx.Row) (AppRecord, error) {
	var r AppRecord
	err := row.Scan(&r.App, &r.TenantID, &r.Spec, &r.SpecSHA256, &r.State, &r.Version, &r.UpdatedAt, &r.RegistryAuth)
	if errors.Is(err, pgx.ErrNoRows) {
		return AppRecord{}, ErrNotFound
	}
	return r, err
}

// App returns one app record, active or deleted.
func (s *Store) App(ctx context.Context, app string) (AppRecord, error) {
	return scanApp(s.pool.QueryRow(ctx, `SELECT `+appColumns+` FROM app_registry WHERE app=$1`, app))
}

// Apps lists the tenant's apps.
func (s *Store) Apps(ctx context.Context, tenant string) ([]AppRecord, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+appColumns+` FROM app_registry WHERE tenant_id=$1 ORDER BY app`, tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AppRecord
	for rows.Next() {
		r, err := scanApp(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DeleteApp stops new sessions at once; agents retire replicas as they empty.
func (s *Store) DeleteApp(ctx context.Context, tenant, app string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE app_registry SET state='deleted', updated_at=now() WHERE app=$1 AND tenant_id=$2`, app, tenant)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	return nil
}

// AppStatus summarises replicas, open sessions and usage for one app.
type AppStatus struct {
	Replicas       map[string]int `json:"replicas"`
	OpenSessions   int            `json:"open_sessions"`
	Sessions       int            `json:"metered_sessions"`
	SessionMinutes float64        `json:"session_minutes"`
}

func (s *Store) Status(ctx context.Context, app string) (AppStatus, error) {
	st := AppStatus{Replicas: map[string]int{}}
	rows, err := s.pool.Query(ctx, `SELECT state, count(*)::int FROM app_replicas WHERE app=$1 AND state NOT IN ('removed') GROUP BY state`, app)
	if err != nil {
		return st, err
	}
	for rows.Next() {
		var state string
		var n int
		if err := rows.Scan(&state, &n); err != nil {
			rows.Close()
			return st, err
		}
		st.Replicas[state] = n
	}
	rows.Close()
	err = s.pool.QueryRow(ctx, `
SELECT (SELECT count(*)::int FROM app_sessions WHERE app=$1 AND state<>'ended'),
       (SELECT count(*)::int FROM app_usage WHERE app=$1),
       (SELECT COALESCE(sum(session_minutes),0) FROM app_usage WHERE app=$1)`, app).Scan(&st.OpenSessions, &st.Sessions, &st.SessionMinutes)
	return st, err
}

// UsageTotal is session-minutes per app for one tenant.
type UsageTotal struct {
	App            string  `json:"app"`
	Sessions       int     `json:"sessions"`
	SessionMinutes float64 `json:"session_minutes"`
}

func (s *Store) UsageTotals(ctx context.Context, tenant string) ([]UsageTotal, error) {
	rows, err := s.pool.Query(ctx, `
SELECT app, count(*)::int, sum(session_minutes) FROM app_usage WHERE tenant_id=$1 GROUP BY app ORDER BY app`, tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UsageTotal
	for rows.Next() {
		var u UsageTotal
		if err := rows.Scan(&u.App, &u.Sessions, &u.SessionMinutes); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// PutLogs stores a bounded output tail for one of the agent's own replicas.
func (s *Store) PutLogs(ctx context.Context, m Member, replicaID, tail string) error {
	tail = boundedReplicaLog(tail)
	return s.inTx(ctx, m, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO app_replica_logs (replica_id, tail, updated_at)
SELECT replica_id, $4, now() FROM app_replicas WHERE replica_id=$1 AND agent_id=$2 AND agent_epoch=$3
ON CONFLICT (replica_id) DO UPDATE SET tail=EXCLUDED.tail, updated_at=now()`, replicaID, m.ID, m.Epoch, tail)
		return err
	})
}

// boundedReplicaLog is the single write point for stored output tails (app output, startup
// and recycle failures): credentials are redacted, then the tail is bounded (ADR-067).
func boundedReplicaLog(tail string) string {
	tail = diagnostics.Redact(tail)
	if len(tail) > appcontrol.MaxReplicaLogBytes {
		tail = tail[len(tail)-appcontrol.MaxReplicaLogBytes:]
	}
	for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	// PostgreSQL text rejects invalid UTF-8 and NUL bytes.
	return strings.ReplaceAll(strings.ToValidUTF8(tail, "?"), "\x00", "?")
}

// ReplicaLog is one replica's latest output tail.
type ReplicaLog struct {
	ReplicaID string    `json:"replica_id"`
	State     string    `json:"state"`
	Tail      string    `json:"tail"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (s *Store) Logs(ctx context.Context, app string) ([]ReplicaLog, error) {
	rows, err := s.pool.Query(ctx, `
SELECT r.replica_id, r.state, l.tail, l.updated_at
FROM app_replica_logs l JOIN app_replicas r USING (replica_id)
WHERE r.app=$1 ORDER BY l.updated_at DESC LIMIT 20`, app)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReplicaLog
	for rows.Next() {
		var l ReplicaLog
		if err := rows.Scan(&l.ReplicaID, &l.State, &l.Tail, &l.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// CreateAgentToken issues a token that authorizes exactly one agent ID (ADR-060). The plaintext
// is returned once; only its SHA-256 is stored.
func (s *Store) CreateAgentToken(ctx context.Context, agentID string) (string, error) {
	if agentID == "" || len(agentID) > 128 {
		return "", errors.New("appdir: invalid agent id")
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	token := "at_" + hex.EncodeToString(raw[:])
	_, err := s.pool.Exec(ctx, `INSERT INTO app_agent_tokens (token_hash, agent_id) VALUES ($1,$2)`, hashKey(token), agentID)
	return token, err
}

// AgentForToken resolves a live agent token to the one agent ID it authorizes.
func (s *Store) AgentForToken(ctx context.Context, token string) (string, error) {
	if len(token) < 16 {
		return "", ErrUnauthorized
	}
	var agent string
	err := s.pool.QueryRow(ctx, `SELECT agent_id FROM app_agent_tokens WHERE token_hash=$1 AND revoked_at IS NULL`, hashKey(token)).Scan(&agent)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrUnauthorized
	}
	return agent, err
}

// AddWaiter records one session waiting for capacity (ADR-061). The expiry bounds the leftover
// if the gateway crashes while the session waits.
func (s *Store) AddWaiter(ctx context.Context, m Member, app string, ttl time.Duration) (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	id := "w_" + hex.EncodeToString(raw[:])
	err := s.inTx(ctx, m, func(tx pgx.Tx) error {
		var tenant string
		err := tx.QueryRow(ctx, "SELECT tenant_id FROM app_registry WHERE app=$1 AND state='active'", app).Scan(&tenant)
		if errors.Is(err, pgx.ErrNoRows) {
			return errAppUnavailable
		}
		if err != nil {
			return err
		}
		if strings.HasPrefix(tenant, "org_") {
			var archiving bool
			if err := tx.QueryRow(ctx, "SELECT archive_requested_at IS NOT NULL FROM app_organizations WHERE org_id=$1 FOR SHARE", tenant).Scan(&archiving); err != nil {
				return err
			}
			if archiving {
				return errAppUnavailable
			}
			if err := checkQueueLimit(ctx, tx, tenant, app, ""); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO app_waiters (waiter_id, app, gateway_id, expires_at)
VALUES ($1,$2,$3, clock_timestamp() + make_interval(secs => $4::float8))`, id, app, m.ID, ttl.Seconds())
		return err
	})
	return id, err
}

// RemoveWaiter deletes a waiter once its session is admitted or refused.
func (s *Store) RemoveWaiter(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM app_waiters WHERE waiter_id=$1`, id)
	return err
}

// RevokeAgentTokens revokes every token of one agent (its allocation was released).
func (s *Store) RevokeAgentTokens(ctx context.Context, agentID string) error {
	_, err := s.pool.Exec(ctx, `UPDATE app_agent_tokens SET revoked_at=now() WHERE agent_id=$1 AND revoked_at IS NULL`, agentID)
	return err
}

// UsageSession is one metered session as a tenant sees it (ADR-062 usage matching).
type UsageSession struct {
	SessionID      string    `json:"session_id"`
	App            string    `json:"app"`
	Reason         string    `json:"reason"`
	SessionMinutes float64   `json:"session_minutes"`
	StartedAt      time.Time `json:"started_at"`
}

// UsageSessions lists the tenant's metered sessions, optionally for one app.
func (s *Store) UsageSessions(ctx context.Context, tenant, app string) ([]UsageSession, error) {
	rows, err := s.pool.Query(ctx, `
SELECT session_id, app, reason, session_minutes, started_at FROM app_usage
WHERE tenant_id=$1 AND ($2='' OR app=$2) ORDER BY started_at, session_id`, tenant, app)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UsageSession
	for rows.Next() {
		var u UsageSession
		if err := rows.Scan(&u.SessionID, &u.App, &u.Reason, &u.SessionMinutes, &u.StartedAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// AllocationTime is one allocation's lifetime for cost estimates (operator view).
type AllocationTime struct {
	ID        string    `json:"allocation_id"`
	App       string    `json:"app"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// ReleaseReason says why the controller released it ("dead", "idle", ...), if it did.
	ReleaseReason string `json:"release_reason,omitempty"`
	// CatalogPlacement is the fleet placement the worker was made on (ADR-106), if any.
	CatalogPlacement string `json:"catalog_placement,omitempty"`
	// RunningImage is the image its newest replica reported before readiness (0069), if any.
	RunningImage string `json:"running_image,omitempty"`
}

// AllocationTimeline lists a cluster's non-orphan allocations with their lifetimes.
func (s *Store) AllocationTimeline(ctx context.Context, cluster string) ([]AllocationTime, error) {
	rows, err := s.pool.Query(ctx, `
SELECT a.allocation_id, a.app, a.state, a.created_at, a.updated_at, a.release_reason,
       -- Read through to_jsonb so a schema before migrations 0068/0069 answers '' rather
       -- than failing the whole ledger read.
       COALESCE(to_jsonb(a)->>'catalog_placement', ''),
       COALESCE((SELECT to_jsonb(r)->>'running_image' FROM app_replicas r
                 WHERE r.agent_id = a.allocation_id AND to_jsonb(r)->>'running_image' IS NOT NULL
                 ORDER BY r.updated_at DESC LIMIT 1), '')
FROM app_allocations a
WHERE a.cluster=$1 AND NOT a.orphan ORDER BY a.created_at, a.allocation_id`, cluster)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AllocationTime
	for rows.Next() {
		var a AllocationTime
		if err := rows.Scan(&a.ID, &a.App, &a.State, &a.CreatedAt, &a.UpdatedAt, &a.ReleaseReason, &a.CatalogPlacement, &a.RunningImage); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
