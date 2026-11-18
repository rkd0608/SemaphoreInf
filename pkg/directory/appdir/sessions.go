package appdir

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

var (
	errAppUnavailable  = errors.New("appdir: serving app unavailable")
	errRevisionChanged = errors.New("appdir: serving revision changed")
)

// Admit pins a new session to a live, ready replica of exactly this spec with a free slot.
// The pick, the held increment and the session row commit together or not at all.
func (s *Store) Admit(ctx context.Context, m Member, tenant, app, specSHA256 string) (Admission, error) {
	return s.admit(ctx, m, tenant, app, specSHA256, false, nil)
}

func (s *Store) admitCurrent(ctx context.Context, m Member, tenant, app, specSHA256 string) (Admission, error) {
	return s.admit(ctx, m, tenant, app, specSHA256, true, nil)
}

func (s *Store) admit(ctx context.Context, m Member, tenant, app, specSHA256 string, checkRegistry bool, claim *grantClaim) (Admission, error) {
	if m.Kind != KindGateway || tenant == "" || app == "" || specSHA256 == "" {
		return Admission{}, errors.New("appdir: invalid admission")
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return Admission{}, err
	}
	a := Admission{SessionID: hex.EncodeToString(id[:]), TenantID: tenant, App: app}
	var waiting, quotaWait, wroteClaim bool
	err := s.inTx(ctx, m, func(tx pgx.Tx) error {
		revisionFilter := ""
		var revision string
		args := []any{app, specSHA256}
		orgApp := strings.HasPrefix(tenant, "org_")
		if claim != nil {
			// Serialize session policy updates and issuer revocation with grant admission.
			var id string
			err := tx.QueryRow(ctx, "SELECT org_id FROM app_organizations WHERE org_id=$1 FOR SHARE", tenant).Scan(&id)
			if errors.Is(err, pgx.ErrNoRows) {
				return appcontrol.ErrSessionGrant
			}
			if err != nil {
				return err
			}
		}
		if checkRegistry || orgApp {
			var digest string
			err := tx.QueryRow(ctx, `
SELECT spec_sha256 FROM app_registry WHERE app=$1 AND tenant_id=$2 AND state='active' FOR SHARE`,
				app, tenant).Scan(&digest)
			if errors.Is(err, pgx.ErrNoRows) {
				return errAppUnavailable
			}
			if err != nil {
				return err
			}
			if orgApp {
				var mode string
				err := tx.QueryRow(ctx, `
SELECT active_revision_id,admission_mode FROM app_org_revision_state WHERE org_id=$1 AND app=$2`,
					tenant, app).Scan(&revision, &mode)
				if errors.Is(err, pgx.ErrNoRows) {
					return errAppUnavailable
				}
				if err != nil {
					return err
				}
				switch mode {
				case "paused":
					return appcontrol.ErrAppPaused
				case "suspended":
					return appcontrol.ErrAppSuspended
				}
				// A replica behind a mutual TLS ingress is admittable only after a gateway has
				// probed its health path through that route at the current generation.
				revisionFilter = " AND r.org_revision_id=$3 AND " + replicaIngressReady
				args = append(args, revision)
			}
			if digest != specSHA256 {
				return errRevisionChanged
			}
		}
		if claim != nil && claim.resident {
			revisionFilter += " AND r.ingress_identity IS NOT NULL"
		}
		if claim != nil {
			if err := lockGrant(ctx, tx, claim, tenant, app); err != nil {
				return err
			}
			err := applyGrantPolicy(ctx, tx, claim, tenant, app)
			if errors.Is(err, appcontrol.ErrSessionQuota) {
				// Wait in line for the quota instead of retrying from outside, where later
				// arrivals could take each freed slot first.
				if err := checkQueueLimit(ctx, tx, tenant, app, claim.hash); err != nil {
					return err
				}
				quotaWait = true
				return queueGrant(ctx, tx, claim, m, app, waitQuota)
			}
			if err != nil {
				return err
			}
			// First come, first served: an older waiter for the app is admitted first.
			ahead, err := olderWaiter(ctx, tx, app, claim.hash)
			if err != nil {
				return err
			}
			if ahead {
				if err := checkQueueLimit(ctx, tx, tenant, app, claim.hash); err != nil {
					return err
				}
				waiting = true
				return queueGrant(ctx, tx, claim, m, app, waitCapacity)
			}
		}
		replicaLock := "FOR UPDATE OF r SKIP LOCKED"
		if claim != nil {
			// Lock both while granting the session. SKIP LOCKED avoids waiting on an
			// agent rejoin that holds its member lock and is settling old replicas.
			replicaLock += " FOR SHARE OF ag SKIP LOCKED"
		}
		// Organization replicas may carry a mutual TLS ingress identity (migration 0030).
		ingressColumn := "''"
		if orgApp {
			ingressColumn = "COALESCE(r.ingress_identity,'')"
		}
		err := tx.QueryRow(ctx, `
SELECT r.replica_id, r.endpoint, r.generation, `+ingressColumn+`, COALESCE(r.ice_address,'')
FROM app_replicas r
JOIN app_members ag ON ag.member_id = r.agent_id AND ag.epoch = r.agent_epoch AND ag.expires_at > clock_timestamp()
WHERE r.app=$1 AND r.spec_sha256=$2 AND r.state='ready' AND r.held < r.capacity`+revisionFilter+`
ORDER BY r.held, r.replica_id
LIMIT 1
`+replicaLock, args...).Scan(&a.ReplicaID, &a.Endpoint, &a.Generation, &a.IngressIdentity, &a.ICEAddress)
		if errors.Is(err, pgx.ErrNoRows) {
			if claim != nil {
				if err := checkQueueLimit(ctx, tx, tenant, app, claim.hash); err != nil {
					return err
				}
				waiting = true
				return queueGrant(ctx, tx, claim, m, app, waitCapacity)
			}
			return ErrNoCapacity
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE app_replicas SET held = held + 1, updated_at=now() WHERE replica_id=$1`, a.ReplicaID); err != nil {
			return err
		}
		var resumeHash string
		if claim != nil && claim.resident {
			resumeHash = hashKey(claim.resumeGrant)
		}
		_, err = tx.Exec(ctx, `
INSERT INTO app_sessions (session_id, tenant_id, app, replica_id, generation, gateway_id, gateway_epoch, state, admitted_at, upstream_touched, attachment_epoch, resume_hash)
VALUES ($1,$2,$3,$4,$5,$6,$7,'admitted',now(),false,CASE WHEN $8<>'' THEN 1 END,NULLIF($8,''))`,
			a.SessionID, tenant, app, a.ReplicaID, a.Generation, m.ID, m.Epoch, resumeHash)
		if err == nil && claim != nil {
			err = consumeGrant(ctx, tx, m, claim, a, revision)
			if err == nil && claim.attach != nil {
				err = recordAttachment(ctx, tx, a.SessionID, claim)
			}
			wroteClaim = err == nil
		}
		return err
	})
	if err != nil {
		if !wroteClaim || errors.Is(err, pgx.ErrTxCommitRollback) || ctx.Err() != nil {
			return Admission{}, err
		}
		recovery, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if !s.committedGrantClaim(recovery, m, claim, a) {
			return Admission{}, err
		}
	}
	if quotaWait {
		return Admission{}, appcontrol.ErrSessionQuota
	}
	if waiting {
		return Admission{}, ErrNoCapacity
	}
	return a, nil
}

// Connected starts the usage clock once both client and upstream handshakes succeeded.
func (s *Store) Connected(ctx context.Context, m Member, sessionID string) error {
	return s.connected(ctx, m, sessionID, false, 0)
}

// beginUpstream records possible contact before the gateway sends anything to the replica.
// A grant must have time left for the entire dial before the abandonment sweep can recycle it.
func (s *Store) beginUpstream(ctx context.Context, m Member, sessionID string, attachmentEpoch int64, granted bool, dialTimeout time.Duration) error {
	return s.inTx(ctx, m, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE app_sessions SET upstream_touched=true
WHERE session_id=$1 AND gateway_id=$2 AND gateway_epoch=$3 AND COALESCE(attachment_epoch,0)=$6
  AND end_requested_at IS NULL AND (
    (state='admitted' AND (NOT $4 OR `+handshakeStart+`+make_interval(secs => $5)>clock_timestamp()))
    OR (state='connected' AND reattach_until>clock_timestamp())
  )`, sessionID, m.ID, m.Epoch, granted, (grantHandshakeTimeout - dialTimeout).Seconds(), attachmentEpoch)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrFenced
		}
		return err
	})
}

func (s *Store) connected(ctx context.Context, m Member, sessionID string, granted bool, maxDuration time.Duration) error {
	query := `
UPDATE app_sessions SET state='connected', started_at=now(), upstream_touched=true,
  resident_expires_at=CASE WHEN attachment_epoch IS NOT NULL THEN now()+make_interval(secs => $4) END
WHERE session_id=$1 AND gateway_id=$2 AND gateway_epoch=$3 AND state='admitted' AND end_requested_at IS NULL`
	args := []any{sessionID, m.ID, m.Epoch, maxDuration.Seconds()}
	if granted {
		query += " AND " + handshakeStart + "+make_interval(secs => $5)>clock_timestamp()"
		args = append(args, grantHandshakeTimeout.Seconds())
	}
	return s.inTx(ctx, m, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, query, args...)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrFenced
		}
		return nil
	})
}

// normalSessionEnd reports an end that leaves the app's process in a known state: the client
// closed or went away, a session limit was reached, the organization ended it, or the gateway
// shut down. The app sees each as a client leaving. Any other reason, including one this
// version does not know, restarts a reused replica: when in doubt, restart (ADR-089).
func normalSessionEnd(reason string) bool {
	switch reason {
	case "closed", "client_disconnected", "idle_timeout", "max_duration", "gateway_shutdown", appcontrol.EndedByOrg:
		return true
	}
	return false
}

// Release ends a session exactly once. After possible upstream contact, incomplete setup
// requires a restart even under reuse. A completed setup follows the app's recycle policy.
func (s *Store) Release(ctx context.Context, m Member, sessionID, reason string, touched bool) error {
	return s.releaseAttachment(ctx, m, sessionID, 0, reason, touched)
}

func (s *Store) releaseAttachment(ctx context.Context, m Member, sessionID string, attachmentEpoch int64, reason string, touched bool) error {
	if reason == "" {
		return errors.New("appdir: release reason required")
	}
	return s.inTx(ctx, m, func(tx pgx.Tx) error {
		var state, replica string
		var recordedTouch, endRequested bool
		err := tx.QueryRow(ctx, `
SELECT state, replica_id, upstream_touched, end_requested_at IS NOT NULL FROM app_sessions
WHERE session_id=$1 AND gateway_id=$2 AND gateway_epoch=$3 AND COALESCE(attachment_epoch,0)=$4
  AND detached_until IS NULL FOR UPDATE`, sessionID, m.ID, m.Epoch, attachmentEpoch).
			Scan(&state, &replica, &recordedTouch, &endRequested)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrFenced
		}
		if err != nil || state == "ended" {
			return err
		}
		// A reused replica restarts after incomplete setup or any abnormal end (ADR-089).
		incomplete := state == "admitted" || reason == "handshake_failed" || !normalSessionEnd(reason)
		if endRequested {
			reason = appcontrol.EndedByOrg
		}
		if _, err := tx.Exec(ctx, `
UPDATE app_sessions SET state='ended', ended_at=GREATEST(LEAST(now(),reattach_until), COALESCE(started_at, admitted_at)),
  end_reason=$2, detached_until=NULL, reattach_until=NULL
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
    state = CASE WHEN $2 AND (restart_after_session OR $3) AND state='ready' THEN 'draining' ELSE state END
WHERE replica_id=$1 AND state NOT IN ('lost','removed')`, replica, touched || recordedTouch, incomplete)
		return err
	})
}

// Ended reports which of the gateway's sessions the directory has already ended (for example
// replica_lost), so the gateway can close those client connections with an explicit reason.
func (s *Store) Ended(ctx context.Context, m Member, sessionIDs []string) (map[string]string, error) {
	return s.sessionClosures(ctx, m, sessionIDs, false)
}

// sessionClosures includes organization end requests when called by the owning gateway.
func (s *Store) sessionClosures(ctx context.Context, m Member, sessionIDs []string, includeRequests bool) (map[string]string, error) {
	out := map[string]string{}
	if len(sessionIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
SELECT session_id, CASE WHEN state='ended' THEN end_reason ELSE $5 END FROM app_sessions
WHERE gateway_id=$1 AND gateway_epoch=$3 AND session_id = ANY($2)
  AND (state='ended' OR ($4 AND end_requested_at IS NOT NULL))`, m.ID, sessionIDs, m.Epoch, includeRequests, appcontrol.EndedByOrg)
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
