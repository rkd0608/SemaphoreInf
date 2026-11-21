package appdir

import (
	"context"
	"encoding/hex"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

const (
	OrgMintSessions       = "sessions:mint"
	grantHandshakeTimeout = 30 * time.Second
)

type SessionGrant struct {
	Token       string    `json:"token"`
	ExpiresAt   time.Time `json:"expires_at"`
	MaxDuration int       `json:"max_duration_s"`
}

// SetOrgSessionLimit sets an operator-owned limit. An empty app covers the entire org.
// Zero clears the explicit limit. Existing sessions finish normally.
func (s *Store) SetOrgSessionLimit(ctx context.Context, org, app string, maxHeld int) error {
	return s.UpdateOrgSessionLimits(ctx, org, app, &maxHeld, nil)
}

// UpdateOrgSessionLimits changes only the supplied limits. A zero value clears that limit.
func (s *Store) UpdateOrgSessionLimits(ctx context.Context, org, app string, maxHeld, maxDuration *int) error {
	return s.UpdateOrgAdmissionLimits(ctx, org, app, maxHeld, maxDuration, nil)
}

// UpdateOrgAdmissionLimits changes the supplied held, duration, and queue limits.
// Zero clears a limit. A lower queue limit applies to new waiters.
func (s *Store) UpdateOrgAdmissionLimits(ctx context.Context, org, app string, maxHeld, maxDuration, maxQueued *int) error {
	if (maxHeld == nil && maxDuration == nil && maxQueued == nil) ||
		(maxHeld != nil && (*maxHeld < 0 || *maxHeld > math.MaxInt32)) ||
		(maxQueued != nil && (*maxQueued < 0 || *maxQueued > math.MaxInt32)) ||
		(maxDuration != nil && (*maxDuration < 0 || *maxDuration > 86400)) {
		return ErrOrgConflict
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var archiving bool
	err = tx.QueryRow(ctx, "SELECT archive_requested_at IS NOT NULL FROM app_organizations WHERE org_id=$1 FOR UPDATE", org).Scan(&archiving)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if archiving {
		return ErrOrgArchiving
	}
	if app != "" {
		var exists bool
		err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app_registry WHERE tenant_id=$1 AND app=$2)", org, app).Scan(&exists)
		if err != nil {
			return err
		}
		if !exists {
			return ErrNotFound
		}
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO app_org_session_limits (org_id,app,max_held,max_duration_s,max_queued)
VALUES ($1,$2,NULLIF($3::integer,0),NULLIF($4::integer,0),NULLIF($5::integer,0))
ON CONFLICT (org_id,app) DO UPDATE SET
    max_held=CASE WHEN $3::integer IS NULL THEN app_org_session_limits.max_held ELSE EXCLUDED.max_held END,
    max_duration_s=CASE WHEN $4::integer IS NULL THEN app_org_session_limits.max_duration_s ELSE EXCLUDED.max_duration_s END,
    max_queued=CASE WHEN $5::integer IS NULL THEN app_org_session_limits.max_queued ELSE EXCLUDED.max_queued END`,
		org, app, maxHeld, maxDuration, maxQueued); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
DELETE FROM app_org_session_limits WHERE org_id=$1 AND app=$2
  AND max_held IS NULL AND max_duration_s IS NULL AND max_queued IS NULL`, org, app); err != nil {
		return err
	}
	target := app
	if target == "" {
		target = org
	}
	if err := auditOrg(ctx, tx, org, orgActor{kind: "operator", id: "platform-admin"}, "session_limit.set", target); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// applyGrantPolicy reads duration caps under the organization share lock. It locks quota
// rows in org-then-app order before counting holds so competing admissions are visible.
func applyGrantPolicy(ctx context.Context, tx pgx.Tx, claim *grantClaim, org, app string) error {
	var orgLimit, appLimit, duration int
	err := tx.QueryRow(ctx, `
WITH quota AS MATERIALIZED (
    SELECT app,max_held FROM app_org_session_limits WHERE org_id=$1 AND app IN ('',$2)
      AND max_held IS NOT NULL ORDER BY app FOR UPDATE
)
SELECT COALESCE((SELECT max_held FROM quota WHERE app=''),0),
       COALESCE((SELECT max_held FROM quota WHERE app=$2),0),
       COALESCE((SELECT min(max_duration_s) FROM app_org_session_limits WHERE org_id=$1 AND app IN ('',$2)),86400)`,
		org, app).Scan(&orgLimit, &appLimit, &duration)
	if err != nil {
		return err
	}
	claim.maxDuration = min(claim.maxDuration, time.Duration(duration)*time.Second)
	if orgLimit == 0 && appLimit == 0 {
		return nil
	}
	var orgHeld, appHeld int
	err = tx.QueryRow(ctx, `
SELECT count(*),count(*) FILTER (WHERE app=$2) FROM app_sessions
WHERE tenant_id=$1 AND state<>'ended'`, org, app).Scan(&orgHeld, &appHeld)
	if err != nil {
		return err
	}
	if (orgLimit > 0 && orgHeld >= orgLimit) || (appLimit > 0 && appHeld >= appLimit) {
		return appcontrol.ErrSessionQuota
	}
	return nil
}

func (s *Store) IssueOrgAppSessionKey(ctx context.Context, token, org, app, name string, ttlSeconds int) (OrgServiceKey, error) {
	if app == "" {
		return OrgServiceKey{}, ErrNotFound
	}
	return s.issueOrgServiceKey(ctx, token, org, app, name, []string{OrgMintSessions}, ttlSeconds)
}

func (s *Store) IssueSessionGrant(ctx context.Context, token, org, app string, maxDuration int) (SessionGrant, error) {
	if maxDuration < 0 || maxDuration > 86400 {
		return SessionGrant{}, ErrOrgConflict
	}
	if maxDuration == 0 {
		maxDuration = 86400
	}
	grant := SessionGrant{Token: newOrgID(appcontrol.SessionGrantPrefix), MaxDuration: maxDuration}
	err := s.orgTx(ctx, token, org, OrgMintSessions, false, func(tx pgx.Tx, actor orgActor) error {
		if actor.kind != "service_key" {
			return ErrForbidden
		}
		err := tx.QueryRow(ctx, `
INSERT INTO app_session_grants (token_hash, issuer_id, org_id, app, audience, expires_at, max_duration_s)
SELECT $1,i.key_id,i.org_id,i.app,'app-websocket',LEAST(k.expires_at,clock_timestamp()+interval '60 seconds'),$5
FROM app_org_session_issuers i JOIN app_org_service_keys k USING (key_id)
JOIN app_registry r ON r.tenant_id=i.org_id AND r.app=i.app
WHERE i.key_id=$2 AND i.org_id=$3 AND i.app=$4 AND r.state='active'
  AND k.revoked_at IS NULL AND k.expires_at>clock_timestamp()
RETURNING expires_at`, hashKey(grant.Token), actor.id, org, app, maxDuration).Scan(&grant.ExpiresAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
	if err != nil {
		return SessionGrant{}, err
	}
	return grant, nil
}

type grantClaim struct {
	tenant          string
	hash, requestID string
	queueUntil      time.Time
	// presentedAt is the directory time the grant was presented. Its expiry is judged then: a
	// grant presented in time keeps its place in line until the client's own deadline.
	presentedAt time.Time
	maxDuration time.Duration
	resident    bool
	resumeGrant string
	// attach is set for a WebRTC admission: the ticket is stored in the same transaction.
	attach *attachTerms
}

// resolveGrant checks a presented grant and returns its organization, hash and the directory
// time it was presented.
func (s *Store) resolveGrant(ctx context.Context, token, app string) (tenant, hash string, presented time.Time, err error) {
	if len(token) != len(appcontrol.SessionGrantPrefix)+64 || !strings.HasPrefix(token, appcontrol.SessionGrantPrefix) {
		return "", "", time.Time{}, appcontrol.ErrSessionGrant
	}
	if _, err := hex.DecodeString(token[len(appcontrol.SessionGrantPrefix):]); err != nil {
		return "", "", time.Time{}, appcontrol.ErrSessionGrant
	}
	hash = hashKey(token)
	err = s.pool.QueryRow(ctx, `
SELECT g.org_id, clock_timestamp() FROM app_session_grants g JOIN app_org_service_keys k ON k.key_id=g.issuer_id
WHERE g.token_hash=$1 AND g.app=$2 AND g.audience='app-websocket' AND g.session_id IS NULL
  AND g.expires_at>clock_timestamp() AND k.revoked_at IS NULL AND k.expires_at>clock_timestamp()`, hash, app).Scan(&tenant, &presented)
	if errors.Is(err, pgx.ErrNoRows) {
		err = appcontrol.ErrSessionGrant
	}
	return tenant, hash, presented, err
}

func (s *Store) sweepAbandonedGrants(ctx context.Context, m Member) error {
	return s.inTx(ctx, m, func(tx pgx.Tx) error {
		// An attached WebRTC session's handshake is timed from its claim; an unattached one
		// waits for its attach window instead (sweepAbandonedAttachments).
		_, err := settleGatewaySessions(ctx, tx, "handshake_timeout", `
s.gateway_id=$2 AND s.gateway_epoch=$3 AND s.state='admitted'
AND CASE WHEN EXISTS (SELECT 1 FROM app_webrtc_attachments wa WHERE wa.session_id=s.session_id)
         THEN (SELECT wa.claimed_at FROM app_webrtc_attachments wa WHERE wa.session_id=s.session_id)
         ELSE s.admitted_at END+make_interval(secs => $4)<=clock_timestamp()
AND EXISTS (SELECT 1 FROM app_session_grants g WHERE g.session_id=s.session_id)`,
			m.ID, m.Epoch, grantHandshakeTimeout.Seconds())
		if err != nil {
			return err
		}
		if err := sweepAbandonedAttachments(ctx, tx); err != nil {
			return err
		}
		if _, err := settleGatewaySessions(ctx, tx, appcontrol.ResidentReattachFailed, `
s.gateway_id=$2 AND s.gateway_epoch=$3 AND s.state='connected' AND s.reattach_until<=clock_timestamp()`, m.ID, m.Epoch); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM app_waiters WHERE grant_hash IS NOT NULL AND expires_at<=clock_timestamp()`)
		return err
	})
}

// lockGrant runs after the gateway and serving app locks, before the replica lock.
// The issuer share lock serializes redemption with revocation.
func lockGrant(ctx context.Context, tx pgx.Tx, claim *grantClaim, tenant, app string) error {
	var seconds int
	err := tx.QueryRow(ctx, `
SELECT g.max_duration_s
FROM app_session_grants g JOIN app_org_service_keys k ON k.key_id=g.issuer_id
WHERE g.token_hash=$1 AND g.org_id=$2 AND g.app=$3 AND g.audience='app-websocket'
  AND g.session_id IS NULL AND g.expires_at>$4
  AND k.revoked_at IS NULL AND k.expires_at>clock_timestamp()
FOR UPDATE OF g FOR SHARE OF k`, claim.hash, tenant, app, claim.presentedAt).Scan(&seconds)
	if errors.Is(err, pgx.ErrNoRows) {
		return appcontrol.ErrSessionGrant
	}
	claim.maxDuration = time.Duration(seconds) * time.Second
	return err
}

// Why a waiter waits (migration 0054). Only capacity waits are demand for workers.
const (
	waitCapacity = "capacity"
	waitQuota    = "quota"
)

// queueGrant records or refreshes the grant's waiter. Its arrival time is kept across
// refreshes, so a long wait keeps its place in line; the reason follows the latest attempt.
func queueGrant(ctx context.Context, tx pgx.Tx, claim *grantClaim, member Member, app, reason string) error {
	_, err := tx.Exec(ctx, `
INSERT INTO app_waiters (waiter_id,app,gateway_id,expires_at,grant_hash,reason)
SELECT $1,$2,$3,clock_timestamp()+make_interval(secs => $4),g.token_hash,$6
FROM app_session_grants g WHERE g.token_hash=$5 AND $4>0
ON CONFLICT (grant_hash) DO UPDATE SET waiter_id=EXCLUDED.waiter_id,gateway_id=EXCLUDED.gateway_id,
    expires_at=EXCLUDED.expires_at,reason=EXCLUDED.reason
WHERE app_waiters.expires_at<=clock_timestamp() OR app_waiters.waiter_id=EXCLUDED.waiter_id`,
		claim.requestID, app, member.ID, time.Until(claim.queueUntil).Seconds(), claim.hash, reason)
	return err
}

// olderWaiter reports whether a live waiter for app arrived before this grant's own waiter,
// or before now when the grant is not yet waiting.
func olderWaiter(ctx context.Context, tx pgx.Tx, app, grantHash string) (bool, error) {
	var ahead bool
	err := tx.QueryRow(ctx, `
SELECT EXISTS (
  SELECT 1 FROM app_waiters w
  WHERE w.app=$1 AND w.expires_at>clock_timestamp() AND w.grant_hash IS NOT NULL AND w.grant_hash<>$2
    AND w.created_at < COALESCE((SELECT created_at FROM app_waiters WHERE grant_hash=$2 AND expires_at>clock_timestamp()),
                                clock_timestamp()))`, app, grantHash).Scan(&ahead)
	return ahead, err
}

func consumeGrant(ctx context.Context, tx pgx.Tx, m Member, claim *grantClaim, a Admission, revision string) error {
	var live bool
	err := tx.QueryRow(ctx, `
SELECT gateway.expires_at>clock_timestamp() AND agent.expires_at>clock_timestamp()
FROM app_members gateway, app_replicas r JOIN app_members agent ON agent.member_id=r.agent_id AND agent.epoch=r.agent_epoch
WHERE gateway.member_id=$1 AND gateway.epoch=$2 AND r.replica_id=$3`, m.ID, m.Epoch, a.ReplicaID).Scan(&live)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !live) {
		return ErrFenced
	}
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
UPDATE app_session_grants g SET session_id=$2
FROM app_org_service_keys k
WHERE g.token_hash=$1 AND g.session_id IS NULL AND g.expires_at>$3
  AND k.key_id=g.issuer_id AND k.expires_at>clock_timestamp() AND k.revoked_at IS NULL`, claim.hash, a.SessionID, claim.presentedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return appcontrol.ErrSessionGrant
	}
	if _, err := tx.Exec(ctx, `
UPDATE app_sessions s SET org_revision_id=$2, allocation_id=(
    SELECT al.allocation_id FROM app_allocations al JOIN app_replicas r ON r.agent_id=al.allocation_id
    WHERE r.replica_id=s.replica_id AND al.app=s.app AND al.spec_sha256=r.spec_sha256 AND al.state='running'
)
WHERE s.session_id=$1`, a.SessionID, revision); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "DELETE FROM app_waiters WHERE grant_hash=$1", claim.hash)
	return err
}

// committedGrantClaim recovers only this request's persisted claim, never a concurrent
// redeemer's. A missing or ambiguous observation cannot authorize an upstream dial.
func (s *Store) committedGrantClaim(ctx context.Context, m Member, claim *grantClaim, a Admission) bool {
	var exists bool
	err := s.pool.QueryRow(ctx, `
SELECT EXISTS (
    SELECT 1 FROM app_session_grants g JOIN app_sessions s ON s.session_id=g.session_id
    JOIN app_members m ON m.member_id=s.gateway_id
    JOIN app_replicas r ON r.replica_id=s.replica_id AND r.generation=s.generation
    JOIN app_members ag ON ag.member_id=r.agent_id AND ag.epoch=r.agent_epoch
    WHERE g.token_hash=$1 AND s.session_id=$2 AND s.gateway_id=$3 AND s.gateway_epoch=$4
      AND m.epoch=$4 AND m.expires_at>clock_timestamp() AND ag.expires_at>clock_timestamp()
      AND r.state IN ('ready','draining')
      AND s.state='admitted' AND s.admitted_at+make_interval(secs => $5)>clock_timestamp()
)`, claim.hash, a.SessionID, m.ID, m.Epoch, grantHandshakeTimeout.Seconds()).Scan(&exists)
	return err == nil && exists
}
