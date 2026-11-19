package appdir

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func insertEvent(t *testing.T, s *Store, org, app, subject string) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), `INSERT INTO app_events (kind, tenant_id, app, subject) VALUES ('test.event', $1, $2, $3)`, org, app, subject); err != nil {
		t.Fatal(err)
	}
}

func subjects(rows []StreamRow[ConsoleEvent]) []string {
	out := make([]string, len(rows))
	for i, e := range rows {
		out[i] = e.Row.Subject
	}
	return out
}

func TestPgEventStreamStartsNowAndFollows(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	insertEvent(t, s, "org_a", "voice", "history")
	first, err := s.StreamEvents(ctx, "org_a", "", StreamCursor{}, 0)
	if err != nil || len(first.Rows) != 0 || first.Cursor.IsZero() || first.Gap {
		t.Fatalf("fresh stream %+v %v", first, err)
	}
	insertEvent(t, s, "org_a", "voice", "a1")
	insertEvent(t, s, "org_b", "voice", "b1") // another organization
	insertEvent(t, s, "org_a", "other", "a2")
	page, err := s.StreamEvents(ctx, "org_a", "", first.Cursor, 0)
	if err != nil || !sameKinds(subjects(page.Rows), "a1", "a2") {
		t.Fatalf("follow %v %v", subjects(page.Rows), err)
	}
	scoped, err := s.StreamEvents(ctx, "org_a", "voice", first.Cursor, 0)
	if err != nil || !sameKinds(subjects(scoped.Rows), "a1") {
		t.Fatalf("app scope %v %v", subjects(scoped.Rows), err)
	}
	again, err := s.StreamEvents(ctx, "org_a", "", page.Cursor, 0)
	if err != nil || len(again.Rows) != 0 {
		t.Fatalf("repeat %v %v", subjects(again.Rows), err)
	}
	// A replay window reaches back for a fresh stream.
	replay, err := s.StreamEvents(ctx, "org_a", "", StreamCursor{}, time.Minute)
	if err != nil || !sameKinds(subjects(replay.Rows), "history", "a1", "a2") {
		t.Fatalf("replay %v %v", subjects(replay.Rows), err)
	}
}

// A transaction that wrote first but commits last is delivered, in commit-safe order, and
// nothing that committed after it is delivered before the stream can be sure of it.
func TestPgEventStreamHoldsBackBehindAnOpenTransaction(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	start, err := s.StreamEvents(ctx, "org_a", "", StreamCursor{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	slow, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = slow.Rollback(ctx) }()
	if _, err := slow.Exec(ctx, `INSERT INTO app_events (kind, tenant_id, subject) VALUES ('test.event', 'org_a', 'slow')`); err != nil {
		t.Fatal(err)
	}
	insertEvent(t, s, "org_a", "", "fast")
	held, err := s.StreamEvents(ctx, "org_a", "", start.Cursor, 0)
	if err != nil || len(held.Rows) != 0 {
		t.Fatalf("delivered past an open transaction: %v %v", subjects(held.Rows), err)
	}
	if err := slow.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	page, err := s.StreamEvents(ctx, "org_a", "", held.Cursor, 0)
	if err != nil || !sameKinds(subjects(page.Rows), "slow", "fast") {
		t.Fatalf("after commit %v %v", subjects(page.Rows), err)
	}
	// An aborted transaction leaves nothing and does not stall the stream.
	aborted, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := aborted.Exec(ctx, `INSERT INTO app_events (kind, tenant_id, subject) VALUES ('test.event', 'org_a', 'aborted')`); err != nil {
		t.Fatal(err)
	}
	_ = aborted.Rollback(ctx)
	insertEvent(t, s, "org_a", "", "after")
	page, err = s.StreamEvents(ctx, "org_a", "", page.Cursor, 0)
	if err != nil || !sameKinds(subjects(page.Rows), "after") {
		t.Fatalf("after abort %v %v", subjects(page.Rows), err)
	}
}

func TestPgEventStreamResumesOnAnotherInstanceWithoutGapsOrRepeats(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	var path string
	if err := s.pool.QueryRow(ctx, `SHOW search_path`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	dsn := os.Getenv("SEMA_TEST_PG")
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	other, err := Open(ctx, dsn+sep+"search_path="+path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	start, err := s.StreamEvents(ctx, "org_a", "", StreamCursor{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO app_events (kind, tenant_id, subject) SELECT 'test.event', 'org_a', 's' || g FROM generate_series(1, 1234) g`); err != nil {
		t.Fatal(err)
	}
	seen, cursor := map[string]bool{}, start.Cursor
	for i := 0; ; i++ {
		reader := s
		if i%2 == 1 {
			reader = other // every other page through the second instance, from the cursor text
		}
		c, err := ParseStreamCursor(cursor.String())
		if err != nil {
			t.Fatal(err)
		}
		page, err := reader.StreamEvents(ctx, "org_a", "", c, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page.Rows {
			if seen[e.Row.Subject] {
				t.Fatalf("repeat %s", e.Row.Subject)
			}
			seen[e.Row.Subject] = true
		}
		cursor = page.Cursor
		if len(page.Rows) == 0 {
			break
		}
	}
	if len(seen) != 1234 {
		t.Fatalf("saw %d of 1234", len(seen))
	}
}

func TestPgEventStreamReportsAPrunedGap(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	start, err := s.StreamEvents(ctx, "org_a", "", StreamCursor{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO app_events (kind, tenant_id, subject, at, shipped_at) VALUES ('test.event', 'org_a', 'old', now() - interval '10 days', now())`); err != nil {
		t.Fatal(err)
	}
	if n, err := s.PruneEvents(ctx, 7*24*time.Hour, 30*24*time.Hour); err != nil || n != 1 {
		t.Fatalf("prune %d %v", n, err)
	}
	page, err := s.StreamEvents(ctx, "org_a", "", start.Cursor, 0)
	if err != nil || !page.Gap {
		t.Fatalf("gap not reported: %+v %v", page, err)
	}
	insertEvent(t, s, "org_a", "", "new")
	later, err := s.StreamEvents(ctx, "org_a", "", page.Cursor, 0)
	if err != nil || later.Gap || !sameKinds(subjects(later.Rows), "new") {
		t.Fatalf("after gap %+v %v", later, err)
	}
	// Nothing pruned: no gap.
	if n, err := s.PruneEvents(ctx, 7*24*time.Hour, 30*24*time.Hour); err != nil || n != 0 {
		t.Fatalf("second prune %d %v", n, err)
	}
}

func TestParseStreamCursor(t *testing.T) {
	c, err := ParseStreamCursor("655748.12")
	if err != nil || c.XID != 655748 || c.ID != 12 || c.String() != "655748.12" {
		t.Fatalf("%+v %v", c, err)
	}
	for _, bad := range []string{"", "1", "x.1", "1.x", "0.1", "1.-1", "1.2.3", strings.Repeat("9", 30) + ".1"} {
		if _, err := ParseStreamCursor(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted %q", bad)
		}
	}
}
