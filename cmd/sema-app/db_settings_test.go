package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestDatabaseSettingsRequiresEnvironmentWithoutLeakingDSN(t *testing.T) {
	for _, dsn := range []string{"", "postgresql://user:private-token@bad host/db"} {
		t.Setenv("SEMA_APP_DSN", dsn)
		var out bytes.Buffer
		err := runDatabaseSettings(nil, &out)
		if err == nil || strings.Contains(err.Error(), "private-token") || out.Len() != 0 {
			t.Fatalf("expected sanitized failure, got %v, %q", err, out.String())
		}
	}
}

func TestPgDatabaseSettingsAndIdleReadbackWithPoolParameters(t *testing.T) {
	dsn := os.Getenv("SEMA_TEST_PG")
	if dsn == "" {
		t.Skip("set SEMA_TEST_PG to a local PostgreSQL 17 database with pg_stat_statements preloaded")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "ALTER ROLE CURRENT_USER SET idle_in_transaction_session_timeout = '5s'"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.Exec(ctx, "ALTER ROLE CURRENT_USER RESET idle_in_transaction_session_timeout") }()
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	t.Setenv("SEMA_APP_DSN", dsn+sep+"pool_max_conns=17")
	var out bytes.Buffer
	if err := runDatabaseSettings(nil, &out); err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err := json.Unmarshal(out.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	if data["main_pool_max_conns"] != float64(17) || data["renewal_pool_max_conns"] != float64(2) || data["statements_usable"] != true || data["track_io_timing"] != true {
		t.Fatalf("unexpected settings: %s", out.String())
	}
	if len(data["pending_restart"].([]any)) != 0 {
		t.Fatalf("pending restart: %v", data)
	}
	out.Reset()
	if err := runDatabaseIdleDefault(nil, &out); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	if data["milliseconds"] != float64(5000) || data["source"] != "user" {
		t.Fatalf("pool settings masked the role default: %s", out.String())
	}
}
