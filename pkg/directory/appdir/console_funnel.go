package appdir

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

// The console's funnel (Plan 39 §9a, R5b): seven typed events a signed-in user's browser
// reports. Accepted events go to the app_events outbox, so the telemetry shipper copies them to
// ClickHouse with everything else (ADR-101). Migration 0122 bounds what one user can write.

// FunnelEvents are the events the console sends, in funnel order.
var FunnelEvents = []string{
	"model_page_view", "first_playground_session", "get_code_copy", "key_created",
	"first_api_session", "first_top_up", "dedicated_deployed",
}

// funnelOnce events count once per user and model ever; the rest once per UTC day.
var funnelOnce = map[string]bool{"first_playground_session": true, "first_api_session": true, "first_top_up": true}

// funnelModel is a catalog ref (owner/name[@date]) or an app name.
var funnelModel = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}(/[a-z0-9][a-z0-9._-]{0,63}(@[0-9]{4}-[0-9]{2}-[0-9]{2})?)?$`)

// FunnelEventInput is one event from the console.
type FunnelEventInput struct {
	Event string `json:"event"`
	Model string `json:"model,omitempty"`
}

// MaxFunnelMarksPerUserDay caps one user's new funnel marks per organization per UTC day.
const MaxFunnelMarksPerUserDay = 200

// ErrFunnelInvalid is an unknown event or a malformed model.
var ErrFunnelInvalid = errors.New("appdir: invalid funnel event")

// RecordFunnelEvent records one funnel event of the signed-in user in org. It reports false
// when the same event was already recorded in its window (the call is then a no-op).
func (s *Store) RecordFunnelEvent(ctx context.Context, token, org string, in FunnelEventInput) (bool, error) {
	in.Model = strings.TrimSpace(in.Model)
	if !validFunnelEvent(in.Event) || (in.Model != "" && !funnelModel.MatchString(in.Model)) {
		return false, ErrFunnelInvalid
	}
	recorded := false
	// write=false: a beacon must not take the organization row's FOR UPDATE lock.
	err := s.orgTx(ctx, token, org, OrgReadApps, false, func(tx pgx.Tx, actor orgActor) error {
		if actor.kind != "human" {
			return ErrForbidden
		}
		sum := sha256.Sum256([]byte("funnel:" + actor.id))
		user := hex.EncodeToString(sum[:16])
		// Bound what one user can write: past the daily cap, events are dropped (not an error).
		var today int
		if err := tx.QueryRow(ctx, `
SELECT count(*) FROM app_funnel_marks
WHERE org_id=$1 AND user_hash=$2 AND created_at >= date_trunc('day', clock_timestamp() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`,
			org, user).Scan(&today); err != nil {
			return fmt.Errorf("funnel cap: %w", err)
		}
		if today >= MaxFunnelMarksPerUserDay {
			return nil
		}
		tag, err := tx.Exec(ctx, `
INSERT INTO app_funnel_marks (org_id, user_hash, event, model, day)
VALUES ($1,$2,$3,$4, CASE WHEN $5 THEN DATE '1970-01-01' ELSE (clock_timestamp() AT TIME ZONE 'UTC')::date END)
ON CONFLICT DO NOTHING`, org, user, in.Event, in.Model, funnelOnce[in.Event])
		if err != nil {
			return fmt.Errorf("funnel mark: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		// tenant_id stays empty: funnel events are ours, not the organization's event stream.
		if _, err := tx.Exec(ctx, `INSERT INTO app_events (kind, tenant_id, subject, fields) VALUES ($1,'','funnel',$2)`,
			"funnel."+in.Event, map[string]any{"org": org, "user": user, "model": in.Model}); err != nil {
			return fmt.Errorf("funnel event: %w", err)
		}
		recorded = true
		return nil
	})
	return recorded, err
}

func validFunnelEvent(e string) bool {
	for _, known := range FunnelEvents {
		if e == known {
			return true
		}
	}
	return false
}
