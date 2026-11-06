package directory

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestUnreachableDirectoryNeverConfirmsAuthority(t *testing.T) {
	if _, err := NewPgLedger(context.Background(), "postgres://%invalid", DefaultLeaseTTL); err == nil {
		t.Fatal("invalid connection accepted")
	}
	dsn := os.Getenv("SEMA_TEST_PG")
	if dsn == "" {
		t.Skip("SEMA_TEST_PG required for lost-authority integration")
	}
	ctx := context.Background()
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := NewPgLedger(canceled, dsn, DefaultLeaseTTL); err == nil {
		t.Fatal("canceled connection confirmed authority")
	}
	_, ledger, cleanup := newTestPg(t, ctx, dsn)
	defer cleanup()
	pg := ledger.(*PgLedger)
	if _, err := pg.TryBump(ctx, "unprovisioned", 0, ReasonSessionCreate, "agent", "runner", time.Now()); !errors.Is(err, ErrUnknownSession) {
		t.Fatalf("missing session: %v", err)
	}
	if _, err := pg.TryBump(ctx, "unprovisioned", 8, ReasonReassign, "agent", "runner", time.Now()); !errors.Is(err, ErrUnknownSession) {
		t.Fatalf("missing CAS target: %v", err)
	}
	if err := pg.Heartbeat(ctx, "unprovisioned", "runner", time.Now()); !errors.Is(err, ErrUnknownSession) {
		t.Fatalf("missing heartbeat target: %v", err)
	}
	pg.Close()
	if _, err := pg.TryBump(ctx, "session", 0, ReasonSessionCreate, "agent", "runner", time.Now()); err == nil {
		t.Fatal("lost pool granted ownership")
	}
	if err := pg.Heartbeat(ctx, "session", "runner", time.Now()); err == nil {
		t.Fatal("lost pool extended ownership")
	}
	if _, err := pg.Current(ctx, "session"); err == nil {
		t.Fatal("lost pool returned an owner")
	}
	if _, err := pg.SweepExpired(ctx, time.Now()); err == nil {
		t.Fatal("lost pool claimed successful sweep")
	}
}

func TestUnknownMemoryLeaseAndExpiryDiagnostics(t *testing.T) {
	ledger := NewMemLedger()
	ctx := context.Background()
	if _, err := ledger.Current(ctx, "unknown"); !errors.Is(err, ErrUnknownSession) {
		t.Fatal(err)
	}
	if err := ledger.Heartbeat(ctx, "unknown", "runner", time.Now()); !errors.Is(err, ErrUnknownSession) {
		t.Fatal(err)
	}
	now := time.Unix(123, 0)
	epoch, err := ledger.TryBump(ctx, "known", 0, ReasonSessionCreate, "agent", "runner", now)
	if err != nil {
		t.Fatal(err)
	}
	if epoch.ExpiredAt(epoch.ExpiresAt.Add(-time.Nanosecond)) || !epoch.ExpiredAt(epoch.ExpiresAt) {
		t.Fatal("expiry boundary drift")
	}
	stale := &StaleEpochError{SessionID: "known", Expected: 1, Current: 2}
	if !strings.Contains(stale.Error(), "known") || !strings.Contains(stale.Error(), "expected 1") || !strings.Contains(stale.Error(), "current 2") {
		t.Fatal("missing CAS diagnostics", stale)
	}
	if !strings.Contains(epoch.String(), "owner=agent/runner") {
		t.Fatal("missing owner in diagnostics")
	}
}
