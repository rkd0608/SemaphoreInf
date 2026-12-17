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
	if finish := appcontrol.BeginAdmissionAttempt(ctx); finish != nil {
		defer finish()
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return Admission{}, err
	}
	a := Admission{SessionID: hex.EncodeToString(id[:]), TenantID: tenant, App: app}
	if s.functionAdmission && claim != nil && claim.attach == nil && !claim.resident && strings.HasPrefix(tenant, "org_") {
		return s.admitFunction(ctx, m, tenant, app, specSHA256, claim, a)
	}
	var waiting, quotaWait, wroteClaim bool
	limits := s.admissionTimeouts()
	err := s.admitTx(ctx, func(tx pgx.Tx) error {
		orgApp := strings.HasPrefix(tenant, "org_")
		p, err := runAdmitPrefix(ctx, tx, m, tenant, app, specSHA256, checkRegistry || orgApp, orgApp, claim, limits)
		if err != nil {
			return err
		}
		behind, behindQuota := false, false
		if claim != nil && !p.quota {
			if behind, behindQuota, err = p.behindWaiters(ctx, tx); err != nil {
				return err
			}
		}
		if claim != nil && (p.quota || behind) {
			// Wait in line instead of retrying from outside, where later arrivals could take
			// each freed slot first: for the quota, or behind older waiters while capacity is
			// scarce (first come, first served).
			if err := checkQueueLimit(ctx, tx, tenant, app, claim.hash); err != nil {
				return err
			}
			if p.quota || behindQuota {
				quotaWait = true
				return queueGrant(ctx, tx, claim, m, app, waitQuota)
			}
			waiting = true
			return queueGrant(ctx, tx, claim, m, app, waitCapacity)
		}
		replicaLock := "FOR UPDATE OF r SKIP LOCKED"
		if claim != nil {
			// Lock both while granting the session. SKIP LOCKED avoids waiting on an
			// agent rejoin that holds its member lock and is settling old replicas.
			replicaLock += " FOR SHARE OF ag SKIP LOCKED"
		}
		err = pickReplica(ctx, tx, &a, ingressIdentityColumn(orgApp), p.filter, replicaLock, p.args...)
		if errors.Is(err, pgx.ErrNoRows) {
			// Every candidate may only be locked by concurrent admitters, not full: wait for
			// one briefly instead of reporting no capacity (plan 25 D0).
			waitingLock := "FOR UPDATE OF r"
			if claim != nil {
				waitingLock += " FOR SHARE OF ag SKIP LOCKED"
			}
			err = pickWaiting(ctx, tx, &a, limits.Lock, ingressIdentityColumn(orgApp), p.filter, waitingLock, p.args...)
		}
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
		err = runAdmitWrites(ctx, tx, m, claim, a, tenant, app, p.revision)
		if err == nil && claim != nil && claim.attach != nil {
			err = recordAttachment(ctx, tx, a.SessionID, claim)
		}
		wroteClaim = err == nil && claim != nil
		return err
	})
	if err != nil {
		if !wroteClaim || errors.Is(err, pgx.ErrTxCommitRollback) || ctx.Err() != nil {
			return Admission{}, classifyAdmissionError(ctx, err)
		}
		recovery, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if !s.committedGrantClaim(recovery, m, claim, a) {
			return Admission{}, classifyAdmissionError(ctx, err)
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

// admitTx is inTx for admission: the member fence travels in the first pipelined batch
// (runAdmitPrefix) instead of a round trip of its own.
func (s *Store) admitTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Connected starts the usage clock once both client and upstream handshakes succeeded.
func (s *Store) Connected(ctx context.Context, m Member, sessionID string) error {
	return s.connected(ctx, m, sessionID, false, 0, 0)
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

// connected starts the usage clock. backdate moves the start earlier by that much, measured on
// the gateway's own clock so no clock skew enters the bill (a streaming request is metered from
// its dispatch to the replica, Plan 39 B1); the start never precedes admission.
func (s *Store) connected(ctx context.Context, m Member, sessionID string, granted bool, maxDuration, backdate time.Duration) error {
	if backdate < 0 {
		backdate = 0
	}
	query := `
UPDATE app_sessions SET state='connected', started_at=GREATEST(admitted_at, now()-make_interval(secs => $5)), upstream_touched=true,
  resident_expires_at=CASE WHEN attachment_epoch IS NOT NULL THEN now()+make_interval(secs => $4) END
WHERE session_id=$1 AND gateway_id=$2 AND gateway_epoch=$3 AND state='admitted' AND end_requested_at IS NULL`
	args := []any{sessionID, m.ID, m.Epoch, maxDuration.Seconds(), backdate.Seconds()}
	if granted {
		query += " AND " + handshakeStart + "+make_interval(secs => $6)>clock_timestamp()"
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
	// /v1/realtime ends (ADR-151 §8): the platform ended a healthy session. model_error is not one.
	case "drain", "insufficient_credit", "unjoined":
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
