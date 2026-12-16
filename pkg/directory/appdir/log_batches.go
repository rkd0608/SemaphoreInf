package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/diagnostics"
)

// App output followed line by line (ADR-103, P22-A6).

const (
	// MaxLogBatchLines and MaxLogBatchBytes bound one batch; even fully JSON-escaped a batch
	// stays under the agent API's body limit.
	MaxLogBatchLines = 256
	MaxLogBatchBytes = 32 << 10
	// MaxLogLineBytes cuts a single line.
	MaxLogLineBytes = 8 << 10
	// logBytesPerMinute caps what one replica stores per minute; the rest becomes a loss marker.
	logBytesPerMinute = 1 << 20
	maxIncarnation    = 128
	streamLogs        = "logs"
	logCutMarker      = " [cut]"
)

// LogLine is one line of app output.
type LogLine struct {
	At     time.Time `json:"t"`
	Stream string    `json:"stream"` // stdout, stderr or platform
	Text   string    `json:"text"`
}

// LogBatch is what an agent sends: numbered per replica and process incarnation, and retried
// with the same number until stored. Dropped counts lines the agent could not keep.
type LogBatch struct {
	ReplicaID   string    `json:"replica_id"`
	Incarnation string    `json:"incarnation"`
	Seq         int64     `json:"seq"`
	Lines       []LogLine `json:"lines"`
	Dropped     int       `json:"dropped"`
}

// LogBatchResult tells the agent whether its replica can still send output.
type LogBatchResult struct {
	Off bool `json:"off"`
}

// LogBatchDirectory is the optional agent directory method for followed output.
type LogBatchDirectory interface {
	PutLogBatch(ctx context.Context, m Member, b LogBatch) (LogBatchResult, error)
}

func cleanLogLine(l LogLine) (LogLine, error) {
	if l.Stream != "stdout" && l.Stream != "stderr" {
		return l, fmt.Errorf("%w: stream must be stdout or stderr", ErrInvalid)
	}
	text := diagnostics.Redact(l.Text)
	if len(text) > MaxLogLineBytes {
		n := MaxLogLineBytes
		for n > 0 && !utf8.RuneStart(text[n]) {
			n--
		}
		text = text[:n] + logCutMarker
	}
	l.Text = strings.ReplaceAll(strings.ToValidUTF8(text, "?"), "\x00", "?")
	l.At = l.At.UTC()
	return l, nil
}

func validLogBatch(b LogBatch) error {
	switch {
	case b.ReplicaID == "" || len(b.ReplicaID) > 200:
		return fmt.Errorf("%w: replica_id", ErrInvalid)
	case b.Incarnation == "" || len(b.Incarnation) > maxIncarnation || strings.HasPrefix(b.Incarnation, "platform:"):
		return fmt.Errorf("%w: incarnation", ErrInvalid)
	case b.Seq <= 0:
		return fmt.Errorf("%w: seq must be positive", ErrInvalid)
	case len(b.Lines) > MaxLogBatchLines:
		return fmt.Errorf("%w: at most %d lines", ErrInvalid, MaxLogBatchLines)
	case b.Dropped < 0 || b.Dropped > 1<<30:
		return fmt.Errorf("%w: dropped", ErrInvalid)
	case len(b.Lines) == 0 && b.Dropped == 0:
		return fmt.Errorf("%w: empty batch", ErrInvalid)
	}
	size := 0
	for _, l := range b.Lines {
		size += len(l.Text)
	}
	if size > MaxLogBatchBytes+MaxLogBatchLines*len(logCutMarker) {
		return fmt.Errorf("%w: at most %d bytes", ErrInvalid, MaxLogBatchBytes)
	}
	return nil
}

// PutLogBatch stores a batch from the agent that owns the replica in its current epoch, for an
// current organization app. A repeated (replica, incarnation, seq) is accepted
// and ignored. Past the per-minute cap the batch is kept only as a loss marker.
func (s *Store) PutLogBatch(ctx context.Context, m Member, b LogBatch) (LogBatchResult, error) {
	if err := validLogBatch(b); err != nil {
		return LogBatchResult{}, err
	}
	lines := make([]LogLine, 0, len(b.Lines))
	size := 0
	for _, l := range b.Lines {
		clean, err := cleanLogLine(l)
		if err != nil {
			return LogBatchResult{}, err
		}
		lines = append(lines, clean)
		size += len(clean.Text)
	}
	var result LogBatchResult
	err := s.inTx(ctx, m, func(tx pgx.Tx) error {
		var org, app, revision string
		err := tx.QueryRow(ctx, `
SELECT v.org_id, v.app, v.revision_id
FROM app_replicas r
JOIN app_org_revisions v ON v.revision_id = r.org_revision_id
WHERE r.replica_id=$1 AND r.agent_id=$2 AND r.agent_epoch=$3`, b.ReplicaID, m.ID, m.Epoch).Scan(&org, &app, &revision)
		if errors.Is(err, pgx.ErrNoRows) {
			// Not this agent's replica (or not an organization app): nothing to collect.
			result.Off = true
			return nil
		}
		if err != nil {
			return err
		}
		var recent int64
		if err := tx.QueryRow(ctx, `
SELECT COALESCE(sum(bytes), 0) FROM app_log_batches
WHERE replica_id=$1 AND created_at > clock_timestamp() - interval '1 minute'`, b.ReplicaID).Scan(&recent); err != nil {
			return err
		}
		dropped := b.Dropped
		if recent+int64(size) > logBytesPerMinute {
			dropped += len(lines)
			lines, size = []LogLine{}, 0
		}
		raw, err := json.Marshal(lines)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
INSERT INTO app_log_batches (org_id, app, revision, replica_id, incarnation, seq, lines, line_count, bytes, dropped)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
ON CONFLICT (replica_id, incarnation, seq) DO NOTHING`,
			org, app, revision, b.ReplicaID, b.Incarnation, b.Seq, raw, len(lines), size, dropped)
		return err
	})
	return result, err
}

// LogBatchView is one stored batch as a follower sees it.
type LogBatchView struct {
	Replica     string        `json:"replica"`
	Revision    string        `json:"revision,omitempty"`
	Incarnation string        `json:"incarnation"`
	Lines       []LogLineView `json:"lines"`
	Dropped     int           `json:"dropped,omitempty"`
}

// LogLineView is a stored line as a reader sees it. SessionID is the session the replica
// was serving when the line was written: set only when exactly one session was connected
// to that replica at that moment. The agent never supplies it.
type LogLineView struct {
	LogLine
	SessionID string `json:"session_id,omitempty"`
}

// LogStreamScope authorizes following an app's output (logs:read).
func (s *Store) LogStreamScope(ctx context.Context, token, org, app string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, consoleReadTimeout)
	defer cancel()
	var scoped string
	err := s.orgTx(ctx, token, org, OrgReadLogs, false, func(tx pgx.Tx, actor orgActor) error {
		var err error
		if scoped, err = actor.scopedApp(app); err != nil {
			return err
		}
		return requireOrgApp(ctx, tx, org, scoped)
	})
	return scoped, err
}

// StreamLogs reads an app's output batches after the cursor, in commit order. The caller has
// authorized the read (LogStreamScope) and passes the scoped app.
func (s *Store) StreamLogs(ctx context.Context, org, app string, after StreamCursor, since time.Duration) (StreamPage[LogBatchView], error) {
	ctx, cancel := context.WithTimeout(ctx, consoleReadTimeout)
	defer cancel()
	var page StreamPage[LogBatchView]
	err := s.readOnlySnapshot(ctx, func(tx pgx.Tx) error {
		var err error
		page, err = streamRead(ctx, tx, streamLogs, "batch_id", "created_at", after, since, `
SELECT xid::text::bigint, batch_id, replica_id, revision, incarnation, lines, dropped FROM app_log_batches
WHERE org_id=$5 AND app=$6 AND created_at >= now() - interval '30 days' AND (revision='' OR revision IN (SELECT revision_id FROM app_org_revisions
  WHERE org_id=$5 AND app=$6 AND created_at>=`+incarnationStart("$5", "$6")+`)) AND HORIZON
ORDER BY xid, batch_id LIMIT $3`,
			func(rows pgx.Rows) (LogBatchView, uint64, int64, error) {
				var v LogBatchView
				var xid uint64
				var id int64
				var raw []byte
				if err := rows.Scan(&xid, &id, &v.Replica, &v.Revision, &v.Incarnation, &raw, &v.Dropped); err != nil {
					return v, 0, 0, err
				}
				var lines []LogLine
				if err := json.Unmarshal(raw, &lines); err != nil {
					return v, 0, 0, fmt.Errorf("log batch %d: %w", id, err)
				}
				v.Lines = make([]LogLineView, len(lines))
				for i, line := range lines {
					v.Lines[i] = LogLineView{LogLine: line}
				}
				return v, xid, id, nil
			}, org, app)
		if err != nil {
			return err
		}
		for i := range page.Rows {
			if err := attributeLogSessions(ctx, tx, org, app, &page.Rows[i].Row); err != nil {
				return err
			}
		}
		return nil
	})
	return page, err
}

type sessionSpan struct {
	id         string
	start, end time.Time
}

// attributeLogSessions marks each line with the session its replica was serving when the
// line was written, when exactly one connected session spans that moment.
func attributeLogSessions(ctx context.Context, tx pgx.Tx, org, app string, batch *LogBatchView) error {
	if batch.Replica == "" || len(batch.Lines) == 0 {
		return nil
	}
	first, last := batch.Lines[0].At, batch.Lines[0].At
	for _, line := range batch.Lines {
		if line.At.Before(first) {
			first = line.At
		}
		if line.At.After(last) {
			last = line.At
		}
	}
	rows, err := tx.Query(ctx, `
SELECT session_id, started_at, COALESCE(ended_at, 'infinity'::timestamptz)
FROM app_sessions
WHERE tenant_id=$1 AND app=$2 AND replica_id=$3 AND started_at IS NOT NULL
  AND started_at<=$5 AND (ended_at IS NULL OR ended_at>=$4)
ORDER BY started_at LIMIT 64`, org, app, batch.Replica, first, last)
	if err != nil {
		return err
	}
	spans, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (sessionSpan, error) {
		var s sessionSpan
		err := row.Scan(&s.id, &s.start, &s.end)
		return s, err
	})
	if err != nil || len(spans) == 0 {
		return err
	}
	for i := range batch.Lines {
		at, match := batch.Lines[i].At, ""
		for _, span := range spans {
			if !at.Before(span.start) && at.Before(span.end) {
				if match != "" {
					match = "" // two sessions on one replica: the line's session is unknown
					break
				}
				match = span.id
			}
		}
		batch.Lines[i].SessionID = match
	}
	return nil
}
