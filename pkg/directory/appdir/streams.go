package appdir

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Live streams read rows in commit order (ADR-103). A cursor is (xid, id): rows are read only
// when their transaction is below the snapshot's xmin, so no later commit can land behind it.

// StreamCursor is a position in a commit-ordered stream. The zero cursor means "not started".
type StreamCursor struct {
	XID uint64
	ID  int64
}

func (c StreamCursor) String() string {
	return strconv.FormatUint(c.XID, 10) + "." + strconv.FormatInt(c.ID, 10)
}

// IsZero reports whether the cursor has not started.
func (c StreamCursor) IsZero() bool { return c.XID == 0 && c.ID == 0 }

// ParseStreamCursor reads a cursor from a client ("xid.id").
func ParseStreamCursor(text string) (StreamCursor, error) {
	xid, id, ok := strings.Cut(text, ".")
	x, errX := strconv.ParseUint(xid, 10, 64)
	n, errN := strconv.ParseInt(id, 10, 64)
	if !ok || len(text) > 41 || errX != nil || errN != nil || n < 0 || x == 0 || x > 1<<62 {
		return StreamCursor{}, fmt.Errorf("%w: invalid stream cursor", ErrInvalid)
	}
	return StreamCursor{XID: x, ID: n}, nil
}

// StreamRow is one streamed row with its own cursor, so a client can resume after any row.
type StreamRow[T any] struct {
	Cursor StreamCursor
	Row    T
}

// StreamPage is one read: rows in commit order, the cursor after them, and whether rows the
// cursor had not yet seen were pruned before it was read (a gap the client must be told of).
type StreamPage[T any] struct {
	Rows   []StreamRow[T]
	Cursor StreamCursor
	Gap    bool
}

const (
	streamEvents   = "events"
	streamPageSize = 500
	// streamMaxReplay bounds the "since" replay of a fresh stream.
	streamMaxReplay = time.Hour
)

// streamRead runs one commit-ordered read. query selects xid::text, id and the row, filtered by
// its own arguments ($5 on), with $1 the cursor xid (text), $2 the cursor id, $3 the page size,
// and "HORIZON" where the bound on (xid, idColumn) goes. since (fresh cursors only) limits the replay window.
func streamRead[T any](ctx context.Context, tx pgx.Tx, stream, idColumn, timeColumn string, after StreamCursor, since time.Duration,
	query string, scan func(pgx.Rows) (T, uint64, int64, error), args ...any,
) (StreamPage[T], error) {
	var page StreamPage[T]
	var horizon uint64
	if err := tx.QueryRow(ctx, `SELECT pg_snapshot_xmin(pg_current_snapshot())::text::bigint`).Scan(&horizon); err != nil {
		return page, err
	}
	// The read and the horizon must share one snapshot: REPEATABLE READ makes the transaction's
	// first statement's snapshot hold for the rest.
	if !after.IsZero() {
		var pruned uint64
		err := tx.QueryRow(ctx, `SELECT pruned_xid::text::bigint FROM app_stream_pruned WHERE stream=$1`, stream).Scan(&pruned)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return page, err
		}
		page.Gap = pruned != 0 && after.XID <= pruned
	}
	from := after
	sinceClause := "true"
	if after.IsZero() {
		if since <= 0 {
			// Start now: everything below the horizon is history.
			page.Cursor = StreamCursor{XID: horizon}
			return page, nil
		}
		sinceClause = fmt.Sprintf(timeColumn+" >= clock_timestamp() - make_interval(secs => %d)", int(min(since, streamMaxReplay).Seconds()))
	}
	full := strings.ReplaceAll(query, "HORIZON", "xid < $4::text::xid8 AND (xid, "+idColumn+") > ($1::text::xid8, $2) AND "+sinceClause)
	rows, err := tx.Query(ctx, full, append([]any{strconv.FormatUint(max(from.XID, 1), 10), from.ID, streamPageSize, strconv.FormatUint(horizon, 10)}, args...)...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	page.Cursor = from
	for rows.Next() {
		row, xid, id, err := scan(rows)
		if err != nil {
			return page, err
		}
		page.Cursor = StreamCursor{XID: xid, ID: id}
		page.Rows = append(page.Rows, StreamRow[T]{Cursor: page.Cursor, Row: row})
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if len(page.Rows) < streamPageSize {
		// Everything below the horizon after the cursor has been read: start there next time.
		page.Cursor = StreamCursor{XID: horizon}
	}
	return page, nil
}

// readOnlySnapshot runs fn in a read-only REPEATABLE READ transaction, so the horizon and the
// rows come from one snapshot.
func (s *Store) readOnlySnapshot(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// StreamEvents reads an organization's events after the cursor, in commit order. The caller
// has authorized the read (ConsoleScope) and passes the scoped app.
func (s *Store) StreamEvents(ctx context.Context, org, app string, after StreamCursor, since time.Duration) (StreamPage[ConsoleEvent], error) {
	ctx, cancel := context.WithTimeout(ctx, consoleReadTimeout)
	defer cancel()
	var page StreamPage[ConsoleEvent]
	err := s.readOnlySnapshot(ctx, func(tx pgx.Tx) error {
		var err error
		page, err = streamRead(ctx, tx, streamEvents, "event_id", "at", after, since, `
SELECT xid::text::bigint, event_id, at, kind, app, revision, subject, fields FROM app_events
WHERE tenant_id=$5 AND ($6='' OR (app=$6 AND at>=`+incarnationStart("$5", "$6")+`)) AND HORIZON
ORDER BY xid, event_id LIMIT $3`,
			func(rows pgx.Rows) (ConsoleEvent, uint64, int64, error) {
				var e ConsoleEvent
				var xid uint64
				var raw []byte
				if err := rows.Scan(&xid, &e.ID, &e.At, &e.Kind, &e.App, &e.Revision, &e.Subject, &raw); err != nil {
					return e, 0, 0, err
				}
				e, err := projectEvent(e, raw)
				return e, xid, e.ID, err
			}, org, app)
		return err
	})
	return page, err
}
