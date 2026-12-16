package appdir

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

const OrgEndSessions = "sessions:end"

type OrgSessionEnd struct {
	SessionID   string     `json:"session_id"`
	Phase       string     `json:"phase"`
	RequestedAt *time.Time `json:"requested_at,omitempty"`
	EndedAt     *time.Time `json:"ended_at,omitempty"`
	EndReason   string     `json:"end_reason,omitempty"`
	// SessionMinutes is the session's settled usage, present once usage has been recorded.
	SessionMinutes *float64 `json:"session_minutes,omitempty"`
}

func (s *Store) IssueOrgAppSessionEndKey(ctx context.Context, token, org, app, name string, ttlSeconds int) (OrgServiceKey, error) {
	if app == "" {
		return OrgServiceKey{}, ErrNotFound
	}
	return s.issueOrgServiceKey(ctx, token, org, app, name, []string{OrgEndSessions}, ttlSeconds)
}

// RequestOrgSessionEnd durably requests closure without taking the gateway's hold.
// A retry returns the same request and its current settlement state.
func (s *Store) RequestOrgSessionEnd(ctx context.Context, token, org, app, id string) (OrgSessionEnd, error) {
	if app == "" || !appcontrol.ValidSessionID(id) {
		return OrgSessionEnd{}, ErrNotFound
	}
	result := OrgSessionEnd{SessionID: id, Phase: "ending"}
	err := s.orgTx(ctx, token, org, OrgEndSessions, true, func(tx pgx.Tx, actor orgActor) error {
		if _, err := actor.scopedApp(app); err != nil {
			return err
		}
		// The session lock serializes this request with attachment and normal release.
		var relayPending bool
		err := tx.QueryRow(ctx, `
SELECT s.end_requested_at, s.ended_at, COALESCE(s.end_reason,''),
       EXISTS (SELECT 1 FROM app_webrtc_attachments wa WHERE wa.session_id=s.session_id
               AND wa.relay_assigned_at IS NOT NULL AND wa.relay_revoked_at IS NULL),
       (SELECT u.session_minutes FROM app_usage u WHERE u.session_id=s.session_id)
FROM app_sessions s WHERE s.tenant_id=$1 AND s.app=$2 AND s.session_id=$3 FOR UPDATE OF s`,
			org, app, id).Scan(&result.RequestedAt, &result.EndedAt, &result.EndReason, &relayPending, &result.SessionMinutes)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if result.EndedAt != nil {
			if !relayPending {
				result.Phase = "ended"
			}
			return nil
		}
		if result.RequestedAt != nil {
			return nil
		}
		if err := tx.QueryRow(ctx, `UPDATE app_sessions SET end_requested_at=clock_timestamp()
WHERE session_id=$1 RETURNING end_requested_at`, id).Scan(&result.RequestedAt); err != nil {
			return err
		}
		return auditOrg(ctx, tx, org, actor, "session.end_requested", id)
	})
	if err != nil {
		return OrgSessionEnd{}, err
	}
	return result, nil
}
