package telemetry

import (
	"bufio"
	"context"
	"encoding/json"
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
