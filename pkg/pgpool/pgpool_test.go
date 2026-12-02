package pgpool

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestPgIdleTransactionBoundAndPoolRecovery(t *testing.T) {
	dsn := os.Getenv("SEMA_TEST_PG")
	if dsn == "" {
		t.Skip("set SEMA_TEST_PG for real PostgreSQL idle timeout proof")
	}
	ctx := t.Context()
	pool, err := New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var setting string
	if err = pool.QueryRow(ctx, "SHOW idle_in_transaction_session_timeout").Scan(&setting); err != nil || setting != "5s" {
		t.Fatalf("idle timeout %q: %v", setting, err)
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		conn.Release()
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, "SELECT 1"); err != nil {
		conn.Release()
		t.Fatal(err)
	}
	time.Sleep(5200 * time.Millisecond)
	_, err = tx.Exec(ctx, "SELECT 1")
	_ = tx.Rollback(context.Background())
	conn.Release()
	if err == nil {
		t.Fatal("server did not terminate the idle transaction")
	}
	if _, err = pool.Exec(ctx, "SELECT 1"); err != nil {
		t.Fatalf("pool did not recover: %v", err)
	}
}

const dsn = "postgres://sema@db.example:5432/sema?sslmode=disable"

// R5 staging, 2026-11-22: a 40 s RDS Multi-AZ failover left the API hung for the rest of the
// run. The pools used pgx defaults: no connect timeout, no ping timeout and four connections
// on a one-vCPU host, so connections to the old primary held every slot.
func TestConfigBoundsEveryWaitOnADeadDatabase(t *testing.T) {
	cfg, err := Config(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cc := cfg.ConnConfig
	if cc.RuntimeParams["idle_in_transaction_session_timeout"] != "5000" {
		t.Fatal("idle transaction bound missing")
	}
	if cc.ConnectTimeout != ConnectTimeout {
		t.Fatalf("connect timeout %v, want %v", cc.ConnectTimeout, ConnectTimeout)
	}
	if cc.DialFunc == nil {
		t.Fatal("no dialer: keepalive and the TCP user timeout would not apply")
	}
	if cfg.PingTimeout != PingTimeout || cfg.PingTimeout <= 0 {
		t.Fatalf("ping timeout %v, want %v", cfg.PingTimeout, PingTimeout)
	}
	if cfg.HealthCheckPeriod > HealthCheckPeriod {
		t.Fatalf("health check every %v, want at most %v", cfg.HealthCheckPeriod, HealthCheckPeriod)
	}
	if cfg.MaxConnLifetime > MaxConnLifetime {
		t.Fatalf("connection lifetime %v, want at most %v", cfg.MaxConnLifetime, MaxConnLifetime)
	}
	if cfg.MaxConns < MinMaxConns {
		t.Fatalf("max connections %d, want at least %d", cfg.MaxConns, MinMaxConns)
	}
}

func TestConfigKeepsStricterSettingsFromTheDSN(t *testing.T) {
	cfg, err := Config(dsn + "&connect_timeout=2&pool_max_conns=3&pool_health_check_period=5s")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ConnConfig.ConnectTimeout != 2*time.Second {
		t.Fatalf("connect timeout %v, want the DSN's 2s", cfg.ConnConfig.ConnectTimeout)
	}
	if cfg.MaxConns != 3 {
		t.Fatalf("max connections %d, want the DSN's 3", cfg.MaxConns)
	}
	if cfg.HealthCheckPeriod != 5*time.Second {
		t.Fatalf("health check %v, want the DSN's 5s", cfg.HealthCheckPeriod)
	}
}

func TestConfigRefusesABadDSNWithoutEchoingIt(t *testing.T) {
	_, err := Config("postgres://user:hunter2@[bad")
	if err == nil {
		t.Fatal("bad DSN accepted")
	}
	if contains(err.Error(), "hunter2") {
		t.Fatalf("error leaks the password: %v", err)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
