package appdir

import (
	"context"
	"encoding/json"
	"time"
)

// Event is one outbox row (ADR-101): a state change written in the transaction that made it.
type Event struct {
	ID       int64           `json:"event_id"`
	At       time.Time       `json:"at"`
	Kind     string          `json:"kind"`
	TenantID string          `json:"tenant_id"`
	App      string          `json:"app"`
	Revision string          `json:"revision"`
	Subject  string          `json:"subject"`
	Fields   json.RawMessage `json:"fields"`
}

// UnshippedEvents returns up to limit events not yet copied to the time-series store, oldest
// first.
func (s *Store) UnshippedEvents(ctx context.Context, limit int) ([]Event, error) {
	rows, err := s.pool.Query(ctx, `
SELECT event_id, at, kind, tenant_id, app, revision, subject, fields
FROM app_events WHERE shipped_at IS NULL AND quarantined_at IS NULL ORDER BY event_id LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.At, &e.Kind, &e.TenantID, &e.App, &e.Revision, &e.Subject, &e.Fields); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// MarkEventsShipped records that the events reached the time-series store.
func (s *Store) MarkEventsShipped(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx, `UPDATE app_events SET shipped_at=clock_timestamp() WHERE event_id = ANY($1) AND shipped_at IS NULL`, ids)
	return err
}

// QuarantineEvent sets aside an event the time-series store refuses while it accepts others, so
// it no longer blocks shipping. The reason is kept short; the row stays until pruned.
func (s *Store) QuarantineEvent(ctx context.Context, id int64, reason string) error {
	if len(reason) > 500 {
		reason = reason[:500]
	}
	_, err := s.pool.Exec(ctx, `UPDATE app_events SET quarantined_at=clock_timestamp(), ship_error=$2 WHERE event_id=$1 AND shipped_at IS NULL`, id, reason)
	return err
}

// PruneEvents removes shipped events older than keep, and any event older than keepUnshipped
// (a store that never ships must not grow without bound; quarantined rows go with them). It
// records the highest transaction it removed, so a stream cursor behind it is told of the gap.
func (s *Store) PruneEvents(ctx context.Context, keep, keepUnshipped time.Duration) (int64, error) {
	var n int64
	err := s.pool.QueryRow(ctx, `
WITH gone AS (
  DELETE FROM app_events
  WHERE (shipped_at IS NOT NULL AND at < clock_timestamp() - make_interval(secs => $1::float8))
     OR at < clock_timestamp() - make_interval(secs => $2::float8)
  RETURNING xid),
mark AS (
  INSERT INTO app_stream_pruned (stream, pruned_xid)
  SELECT 'events', max(xid) FROM gone HAVING max(xid) IS NOT NULL
  ON CONFLICT (stream) DO UPDATE SET pruned_xid = GREATEST(app_stream_pruned.pruned_xid, EXCLUDED.pruned_xid))
SELECT count(*) FROM gone`, keep.Seconds(), keepUnshipped.Seconds()).Scan(&n)
	return n, err
}
