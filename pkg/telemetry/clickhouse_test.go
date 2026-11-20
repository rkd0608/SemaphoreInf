package telemetry

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func TestNewClickHouseRejectsUnsafeEndpointsAndNames(t *testing.T) {
	bad := []string{"", "ftp://h:1", "http://", "http://u:p@h:8123", "http://h:8123/x", "http://h:8123?q=1", "http://h:8123#f"}
	for _, e := range bad {
		if _, err := NewClickHouse(e, "analytics", "", ""); err == nil {
			t.Errorf("endpoint %q accepted", e)
		}
	}
	for _, db := range []string{"", "1x", "a;DROP", "a.b", strings.Repeat("a", 65)} {
		if _, err := NewClickHouse("http://h:8123", db, "", ""); err == nil {
			t.Errorf("database %q accepted", db)
		}
	}
	if _, err := NewClickHouse("https://h:8443/", "analytics_1", "u", "p"); err != nil {
		t.Fatal(err)
	}
}

type recorded struct {
	query, token, user, pass string
	body                     string
}

func fakeClickHouse(t *testing.T, status func(n int) int) (*httptest.Server, func() []recorded) {
	t.Helper()
	var mu sync.Mutex
	var got []recorded
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		u, p, _ := r.BasicAuth()
		mu.Lock()
		got = append(got, recorded{query: r.URL.Query().Get("query"), token: r.URL.Query().Get("insert_deduplication_token"), user: u, pass: p, body: string(body)})
		n := len(got)
		mu.Unlock()
		if code := status(n); code != http.StatusOK {
			http.Error(w, "Code: 241. DB::Exception: "+strings.Repeat("x", 600), code)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []recorded { mu.Lock(); defer mu.Unlock(); return append([]recorded(nil), got...) }
}

func sampleEvents() []appdir.Event {
	at := time.Date(2026, 11, 19, 10, 0, 0, 123456000, time.UTC)
	return []appdir.Event{
		{ID: 7, At: at, Kind: "session.admitted", TenantID: "org_a", App: "voice", Revision: "r1", Subject: "s1", Fields: json.RawMessage(`{"replica":"r"}`)},
		{ID: 9, At: at, Kind: "session.ended", TenantID: "org_a", App: "voice", Revision: "r1", Subject: "s1", Fields: json.RawMessage(`{"reason":"closed"}`)},
	}
}

func TestInsertSendsRowsWithCredentialsAndAStableBatchToken(t *testing.T) {
	srv, got := fakeClickHouse(t, func(int) int { return http.StatusOK })
	c, err := NewClickHouse(srv.URL, "analytics", "semaphore", "pw")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := c.Insert(ctx, sampleEvents()); err != nil {
		t.Fatal(err)
	}
	if err := c.Insert(ctx, sampleEvents()); err != nil {
		t.Fatal(err)
	}
	if err := c.Insert(ctx, nil); err != nil {
		t.Fatal(err)
	}
	reqs := got()
	if len(reqs) != 2 {
		t.Fatalf("requests %d", len(reqs))
	}
	r := reqs[0]
	if r.query != "INSERT INTO analytics.events FORMAT JSONEachRow" || r.user != "semaphore" || r.pass != "pw" {
		t.Fatalf("request %+v", r)
	}
	if r.token == "" || r.token != reqs[1].token {
		t.Fatalf("tokens %q %q", r.token, reqs[1].token)
	}
	sc := bufio.NewScanner(strings.NewReader(r.body))
	var rows []map[string]any
	for sc.Scan() {
		var row map[string]any
		if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	if len(rows) != 2 || rows[0]["event_id"] != float64(7) || rows[0]["at"] != "2026-11-19 10:00:00.123456" ||
		rows[1]["fields"] != `{"reason":"closed"}` || rows[1]["tenant_id"] != "org_a" {
		t.Fatalf("rows %v", rows)
	}
	other := sampleEvents()[:1]
	if err := c.Insert(ctx, other); err != nil {
		t.Fatal(err)
	}
	if got()[2].token == r.token {
		t.Fatal("a different batch reused the token")
	}
}

func TestClickHouseErrorsAreShortAndCarryNoCredentials(t *testing.T) {
	srv, _ := fakeClickHouse(t, func(int) int { return http.StatusInternalServerError })
	c, err := NewClickHouse(srv.URL, "analytics", "semaphore", "secret-pw")
	if err != nil {
		t.Fatal(err)
	}
	err = c.EnsureSchema(context.Background())
	if err == nil || len(err.Error()) > 400 || strings.Contains(err.Error(), "secret-pw") || !strings.Contains(err.Error(), "HTTP 500") || Rejected(err) {
		t.Fatalf("error %v", err)
	}
}

func TestEnsureSchemaCreatesDatabaseEventsAndRollup(t *testing.T) {
	srv, got := fakeClickHouse(t, func(int) int { return http.StatusOK })
	c, _ := NewClickHouse(srv.URL, "analytics", "", "")
	if err := c.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	reqs := got()
	if len(reqs) != 4 || reqs[0].user != "" ||
		!strings.HasPrefix(reqs[0].query, "CREATE DATABASE IF NOT EXISTS analytics") ||
		!strings.Contains(reqs[1].query, "ReplacingMergeTree") ||
		!strings.Contains(reqs[2].query, "AggregatingMergeTree") ||
		!strings.Contains(reqs[3].query, "uniqExactState(event_id)") {
		t.Fatalf("schema statements %+v", reqs)
	}
}

// Against the dev ClickHouse: SEMA_TEST_CLICKHOUSE=http://localhost:8123 with
// SEMA_CLICKHOUSE_USER and SEMA_CLICKHOUSE_PASSWORD.
func realClickHouse(t *testing.T) *ClickHouse {
	t.Helper()
	endpoint := os.Getenv("SEMA_TEST_CLICKHOUSE")
	if endpoint == "" {
		t.Skip("SEMA_TEST_CLICKHOUSE not set")
	}
	db := fmt.Sprintf("telemetry_test_%d", time.Now().UnixNano())
	c, err := NewClickHouse(endpoint, db, os.Getenv("SEMA_CLICKHOUSE_USER"), os.Getenv("SEMA_CLICKHOUSE_PASSWORD"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = c.Query(context.Background(), "DROP DATABASE IF EXISTS "+db) })
	return c
}

func count(t *testing.T, c *ClickHouse, q string) string {
	t.Helper()
	out, err := c.Query(context.Background(), strings.ReplaceAll(q, "DB", c.database))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func TestRealClickHouseCountsAResentBatchOnce(t *testing.T) {
	c := realClickHouse(t)
	ctx := context.Background()
	if err := c.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.EnsureSchema(ctx); err != nil {
		t.Fatal("schema not idempotent:", err)
	}
	evs := sampleEvents()
	for range 2 {
		if err := c.Insert(ctx, evs); err != nil {
			t.Fatal(err)
		}
	}
	// A different batch that overlaps (a crash between insert and mark, then more events).
	more := append(evs[1:], appdir.Event{ID: 10, At: evs[0].At.Add(2 * time.Minute), Kind: "session.ended", TenantID: "org_a", App: "voice", Revision: "r1", Subject: "s2", Fields: json.RawMessage(`{}`)})
	if err := c.Insert(ctx, more); err != nil {
		t.Fatal(err)
	}
	if got := count(t, c, "SELECT count() FROM DB.events FINAL"); got != "3" {
		t.Fatalf("FINAL count %s", got)
	}
	if got := count(t, c, "SELECT uniqExactMerge(events) FROM DB.events_minute WHERE kind='session.ended'"); got != "2" {
		t.Fatalf("rollup ended %s", got)
	}
	if got := count(t, c, "SELECT count() FROM (SELECT minute FROM DB.events_minute GROUP BY minute)"); got != "2" {
		t.Fatalf("minutes %s", got)
	}
	if got := count(t, c, "SELECT fields FROM DB.events FINAL WHERE event_id=9"); got != `{"reason":"closed"}` {
		t.Fatalf("fields %s", got)
	}
	// A value ClickHouse cannot store is a rejection; a missing table is not.
	_, err := c.Query(ctx, "INSERT INTO "+c.database+`.events FORMAT JSONEachRow {"event_id":1,"at":"not a time"}`)
	if !Rejected(err) {
		t.Fatalf("bad value: %v", err)
	}
	if _, err := c.Query(ctx, "SELECT 1 FROM "+c.database+".missing"); err == nil || Rejected(err) {
		t.Fatalf("missing table: %v", err)
	}
	if err := c.Ping(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestRealClickHouseSeriesBucketsScopesAndZeroFills(t *testing.T) {
	c := realClickHouse(t)
	ctx := context.Background()
	if err := c.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 19, 12, 30, 20, 0, time.UTC)
	ev := func(id int64, ago time.Duration, kind, org, app, rev string) appdir.Event {
		return appdir.Event{ID: id, At: now.Add(-ago), Kind: kind, TenantID: org, App: app, Revision: rev, Subject: "s", Fields: json.RawMessage(`{}`)}
	}
	batch := []appdir.Event{
		ev(1, 10*time.Second, "session.ended", "org_a", "voice", "r1"), // current bucket
		ev(2, 50*time.Second, "session.ended", "org_a", "voice", "r2"), // previous minute
		ev(3, 59*time.Minute, "session.ended", "org_a", "voice", "r1"), // first bucket of 1h
		ev(4, 61*time.Minute, "session.ended", "org_a", "voice", "r1"), // outside 1h
		ev(5, 10*time.Second, "session.ended", "org_b", "voice", "r1"), // another organization
		ev(6, 10*time.Second, "session.ended", "org_a", "other", "r1"),
		ev(7, 10*time.Second, "secret.kind", "org_a", "voice", "r1"), // not a chart kind
	}
	for range 2 { // a re-sent batch counts once
		if err := c.Insert(ctx, batch); err != nil {
			t.Fatal(err)
		}
	}
	s, err := c.Series(ctx, SeriesQuery{Org: "org_a", App: "voice", Window: "1h", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	ended := s.Counts["session.ended"]
	if len(s.Buckets) != 60 || len(ended) != 60 || s.Step != 60 || !s.Buckets[59].Equal(time.Date(2026, 11, 19, 12, 30, 0, 0, time.UTC)) {
		t.Fatalf("buckets %d step %d last %v", len(s.Buckets), s.Step, s.Buckets[len(s.Buckets)-1])
	}
	total := 0
	for _, n := range ended {
		total += n
	}
	if ended[59] != 1 || ended[58] != 1 || ended[0] != 1 || total != 3 || len(s.Counts["session.admitted"]) != 60 {
		t.Fatalf("ended %v", ended)
	}
	if _, leaked := s.Counts["secret.kind"]; leaked {
		t.Fatal("unlisted kind returned")
	}
	byRev, err := c.Series(ctx, SeriesQuery{Org: "org_a", App: "voice", Revision: "r2", Window: "6h", Now: now})
	if err != nil || len(byRev.Buckets) != 72 || byRev.Counts["session.ended"][70] != 1 {
		t.Fatalf("revision series %+v %v", byRev.Counts["session.ended"][70:], err)
	}
	// A hostile value is a parameter, not SQL.
	if s, err := c.Series(ctx, SeriesQuery{Org: "org_a' OR '1'='1", Window: "7d", Now: now}); err != nil || s.Counts["session.ended"][len(s.Buckets)-1] != 0 {
		t.Fatalf("injection attempt: %v", err)
	}
	if _, err := c.Series(ctx, SeriesQuery{Org: "org_a", Window: "30d"}); !errors.Is(err, ErrBadWindow) {
		t.Fatalf("bad window: %v", err)
	}
}

func TestRealClickHouseSeriesLatencyMedians(t *testing.T) {
	c := realClickHouse(t)
	ctx := context.Background()
	if err := c.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 20, 12, 30, 20, 0, time.UTC)
	ended := func(id int64, ago time.Duration, fields string) appdir.Event {
		return appdir.Event{ID: id, At: now.Add(-ago), Kind: "session.ended", TenantID: "org_a", App: "voice", Subject: "s", Fields: json.RawMessage(fields)}
	}
	batch := []appdir.Event{
		ended(1, 10*time.Second, `{"first_output_ms":100,"reply_p50_ms":300}`),
		ended(2, 15*time.Second, `{"first_output_ms":300,"reply_p50_ms":500}`),
		ended(3, 20*time.Second, `{"first_output_ms":200}`),
		ended(4, 90*time.Second, `{"reason":"closed"}`), // ended without a measurement
		{ID: 5, At: now.Add(-10 * time.Second), Kind: "session.ended", TenantID: "org_b", App: "voice", Subject: "s", Fields: json.RawMessage(`{"first_output_ms":9999}`)},
	}
	for range 2 { // re-sent rows must not tilt the median
		if err := c.Insert(ctx, batch); err != nil {
			t.Fatal(err)
		}
	}
	s, err := c.Series(ctx, SeriesQuery{Org: "org_a", App: "voice", Window: "1h", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	first, reply := s.Latency["first_output_p50_ms"], s.Latency["reply_p50_ms"]
	if len(first) != 60 || first[59] == nil || *first[59] != 200 || reply[59] == nil || *reply[59] != 400 {
		t.Fatalf("medians %v %v", deref(first[59]), deref(reply[59]))
	}
	if first[58] != nil || reply[58] != nil {
		t.Fatal("a bucket whose session measured nothing shows a median")
	}
}

func deref(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}
