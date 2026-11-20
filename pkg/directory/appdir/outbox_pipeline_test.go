package appdir_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/telemetry"
)

// The whole path: PostgreSQL outbox → shipper → a ClickHouse that is down for a while → every
// event counted once. Needs SEMA_TEST_PG and SEMA_TEST_CLICKHOUSE.
func TestPgOutboxReachesClickHouseExactlyOnceThroughAnOutage(t *testing.T) {
	dsn := os.Getenv("SEMA_TEST_PG")
	if dsn == "" {
		t.Skip("SEMA_TEST_PG not set")
	}
	endpoint := os.Getenv("SEMA_TEST_CLICKHOUSE")
	if endpoint == "" {
		t.Skip("SEMA_TEST_CLICKHOUSE not set")
	}
	user, password := os.Getenv("SEMA_CLICKHOUSE_USER"), os.Getenv("SEMA_CLICKHOUSE_PASSWORD")
	database := fmt.Sprintf("outbox_test_%d", time.Now().UnixNano())
	ch, err := telemetry.NewClickHouse(endpoint, database, user, password)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = ch.Query(context.Background(), "DROP DATABASE IF EXISTS "+database) })
	count := func(q string) string {
		t.Helper()
		out, err := ch.Query(context.Background(), strings.ReplaceAll(q, "DB", database))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	ctx := context.Background()
	schema := fmt.Sprintf("telemetry_%d", time.Now().UnixNano())
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	store, err := appdir.Open(ctx, dsn+sep+"search_path="+schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		store.Close()
		_, _ = admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		_ = admin.Close(ctx)
	})
	m := "../../../infra/migrations/"
	if err := store.Migrate(ctx, m+"0004_app_directory.sql", m+"0005_app_registry.sql", m+"0006_app_allocations.sql", m+"0059_event_outbox.sql", m+"0060_console_reads.sql", m+"0061_event_stream.sql", m+"0062_app_log_batches.sql", m+"0064_session_measures.sql"); err != nil {
		t.Fatal(err)
	}
	const total = 1234
	if _, err := admin.Exec(ctx, `INSERT INTO `+schema+`.app_events (kind, tenant_id, app, subject)
SELECT CASE WHEN g % 3 = 0 THEN 'session.ended' ELSE 'session.admitted' END, 'org_a', 'voice', 's' || g
FROM generate_series(1, $1) g`, total); err != nil {
		t.Fatal(err)
	}

	// A proxy that refuses inserts until it is told ClickHouse is back.
	var up atomic.Bool
	target, _ := url.Parse(endpoint)
	proxy := httputil.NewSingleHostReverseProxy(target)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up.Load() && strings.HasPrefix(r.URL.Query().Get("query"), "INSERT") {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	defer front.Close()
	sink, err := telemetry.NewClickHouse(front.URL, database, user, password)
	if err != nil {
		t.Fatal(err)
	}
	s := &telemetry.Shipper{Source: store, Sink: sink, Batch: 100, Idle: 5 * time.Millisecond, MaxBackoff: 20 * time.Millisecond, Logger: slog.New(slog.DiscardHandler)}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { s.Run(runCtx); close(done) }()
	time.Sleep(150 * time.Millisecond)
	var pending int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM `+schema+`.app_events WHERE shipped_at IS NULL`).Scan(&pending); err != nil || pending != total {
		t.Fatalf("during the outage %d unshipped, %v", pending, err)
	}
	// A second shipper (another controller) racing the first once ClickHouse is back.
	other := &telemetry.Shipper{Source: store, Sink: sink, Batch: 70, Idle: 5 * time.Millisecond, Logger: slog.New(slog.DiscardHandler)}
	go other.Run(runCtx)
	up.Store(true)
	deadline := time.Now().Add(10 * time.Second)
	for pending > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		if err := admin.QueryRow(ctx, `SELECT count(*) FROM `+schema+`.app_events WHERE shipped_at IS NULL`).Scan(&pending); err != nil {
			t.Fatal(err)
		}
	}
	cancel()
	<-done
	if pending != 0 {
		t.Fatalf("%d events never shipped", pending)
	}
	if got := count("SELECT count() FROM DB.events FINAL"); got != fmt.Sprint(total) {
		t.Fatalf("ClickHouse has %s events, PostgreSQL %d", got, total)
	}
	if got := count("SELECT uniqExactMerge(events) FROM DB.events_minute WHERE kind='session.ended'"); got != fmt.Sprint(total/3) {
		t.Fatalf("rollup ended %s want %d", got, total/3)
	}
}
