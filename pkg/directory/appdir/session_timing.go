package appdir

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

const (
	// MaxSessionTimingBatch bounds one trusted operator ingestion transaction.
	MaxSessionTimingBatch = 32
	timingCutoff          = "statement_timestamp()-interval '720 hours'"
	maxSessionTimingMS    = float64((24 * time.Hour) / time.Millisecond)
)

// SessionTimingMeasurement V1 carries fixed numeric client observations. A missing
// measurement is nil. The store never accepts media, app messages or arbitrary keys.
type SessionTimingMeasurement struct {
	Version         int      `json:"schema_version"`
	Transport       string   `json:"transport"`
	WorkloadSHA256  string   `json:"workload_sha256"`
	FirstUsefulMS   *float64 `json:"first_useful_ms"`
	MaxReceiveGapMS *float64 `json:"max_receive_gap_ms"`
	WebSocketPeerMS *float64 `json:"websocket_peer_rtt_ms,omitempty"`
	MatchedEchoMS   *float64 `json:"matched_echo_ms,omitempty"`
	ICEPairRTTMS    *float64 `json:"ice_pair_rtt_ms,omitempty"`
	FrameIntervalMS *float64 `json:"presented_frame_interval_mean_ms,omitempty"`
}

type SessionTimingInput struct {
	SessionID   string                   `json:"session_id"`
	Org         string                   `json:"organization"`
	App         string                   `json:"app"`
	Revision    string                   `json:"revision_id"`
	Measurement SessionTimingMeasurement `json:"measurement"`
}

type SessionTimingRecord struct {
	SessionTimingInput
	EndedAt        time.Time `json:"ended_at"`
	SettledMinutes float64   `json:"settled_minutes"`
}

func (r SessionTimingInput) valid() bool {
	if !appcontrol.ValidSessionID(r.SessionID) {
		return false
	}
	for _, id := range []string{r.Org, r.App, r.Revision} {
		if len(id) > 128 || !urlSafeID(id) {
			return false
		}
	}
	m := r.Measurement
	if m.Version != 1 || m.FirstUsefulMS == nil || m.MaxReceiveGapMS == nil ||
		len(m.WorkloadSHA256) != 64 || strings.ToLower(m.WorkloadSHA256) != m.WorkloadSHA256 {
		return false
	}
	if _, err := hex.DecodeString(m.WorkloadSHA256); err != nil {
		return false
	}
	for _, v := range []*float64{m.FirstUsefulMS, m.MaxReceiveGapMS, m.WebSocketPeerMS, m.MatchedEchoMS, m.ICEPairRTTMS, m.FrameIntervalMS} {
		if v != nil && (math.IsNaN(*v) || *v < 0 || *v > maxSessionTimingMS) {
			return false
		}
	}
	switch m.Transport {
	case "websocket":
		return m.ICEPairRTTMS == nil && m.FrameIntervalMS == nil
	case "webrtc":
		return m.WebSocketPeerMS == nil && m.MatchedEchoMS == nil
	default:
		return false
	}
}

// RecordSessionTiming is the trusted operator ingestion path. The directory resolves
// scope and retention from settled usage and the pinned session revision, atomically.
func (s *Store) RecordSessionTiming(ctx context.Context, batch []SessionTimingInput) error {
	if len(batch) == 0 || len(batch) > MaxSessionTimingBatch {
		return fmt.Errorf("%w: submit 1 to %d settled session observations", ErrInvalid, MaxSessionTimingBatch)
	}
	seen := make(map[string]bool, len(batch))
	for _, r := range batch {
		if !r.valid() || seen[r.SessionID] {
			return fmt.Errorf("%w: invalid or duplicate session timing observation", ErrInvalid)
		}
		seen[r.SessionID] = true
	}
	ctx, cancel := context.WithTimeout(ctx, orgUsageTimeout)
	defer cancel()
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for _, r := range batch {
			if err := recordSessionTiming(ctx, tx, r); err != nil {
				return err
			}
		}
		return nil
	})
}

func recordSessionTiming(ctx context.Context, tx pgx.Tx, r SessionTimingInput) error {
	sample, err := json.Marshal(r.Measurement)
	if err != nil {
		return err
	}
	inserted, err := tx.Exec(ctx, `
INSERT INTO app_session_timing (session_id,org_id,app,revision_id,ended_at,measurement)
SELECT u.session_id,u.tenant_id,u.app,s.org_revision_id,u.ended_at,$5::jsonb
FROM app_usage u
JOIN app_sessions s ON s.session_id=u.session_id AND s.tenant_id=u.tenant_id AND s.app=u.app
JOIN app_org_revisions v ON v.org_id=u.tenant_id AND v.app=u.app AND v.revision_id=s.org_revision_id
WHERE u.session_id=$1 AND u.tenant_id=$2 AND u.app=$3 AND s.org_revision_id=$4
  AND s.state='ended' AND u.ended_at>`+timingCutoff+`
  AND CASE WHEN v.spec->>'webrtc' IS NULL THEN 'websocket' ELSE 'webrtc' END=$6
ON CONFLICT (session_id) DO NOTHING`, r.SessionID, r.Org, r.App, r.Revision, sample, r.Measurement.Transport)
	if err != nil || inserted.RowsAffected() == 1 {
		return err
	}
	var identical bool
	err = tx.QueryRow(ctx, `
SELECT measurement=$5::jsonb FROM app_session_timing
WHERE session_id=$1 AND org_id=$2 AND app=$3 AND revision_id=$4 AND ended_at>`+timingCutoff,
		r.SessionID, r.Org, r.App, r.Revision, sample).Scan(&identical)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err == nil && !identical {
		return ErrOrgConflict
	}
	return err
}

// OrgSessionTiming reads one unexpired observation with normal organization and app
// usage authorization, including app-bound read keys.
func (s *Store) OrgSessionTiming(ctx context.Context, token, org, app, session string) (SessionTimingRecord, error) {
	if app == "" || !appcontrol.ValidSessionID(session) {
		return SessionTimingRecord{}, ErrNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, orgUsageTimeout)
	defer cancel()
	r := SessionTimingRecord{SessionTimingInput: SessionTimingInput{SessionID: session, Org: org, App: app}}
	err := s.orgTx(ctx, token, org, OrgReadUsage, false, func(tx pgx.Tx, actor orgActor) error {
		scoped, err := actor.scopedApp(app)
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `
SELECT t.revision_id,t.measurement,t.ended_at,u.session_minutes
FROM app_session_timing t JOIN app_usage u USING (session_id)
WHERE t.session_id=$1 AND t.org_id=$2 AND t.app=$3 AND u.started_at>=`+incarnationStart("$2", "$3")+` AND t.ended_at>`+timingCutoff,
			session, org, scoped).Scan(&r.Revision, &r.Measurement, &r.EndedAt, &r.SettledMinutes)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
	return r, err
}

// PurgeSessionTiming physically removes a bounded set of expired observations, including
// with older schemas during a rolling deployment. Reports hide them at the cutoff.
func (s *Store) PurgeSessionTiming(ctx context.Context) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var present bool
	if err := s.pool.QueryRow(ctx, "SELECT to_regclass('app_session_timing') IS NOT NULL").Scan(&present); err != nil || !present {
		return 0, err
	}
	result, err := s.pool.Exec(ctx, `
WITH expired AS (
 SELECT session_id FROM app_session_timing WHERE ended_at<=`+timingCutoff+`
 ORDER BY ended_at,session_id LIMIT 256 FOR UPDATE SKIP LOCKED
)
DELETE FROM app_session_timing t USING expired e WHERE t.session_id=e.session_id`)
	return result.RowsAffected(), err
}
