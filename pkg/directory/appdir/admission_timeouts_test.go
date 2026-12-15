package appdir

import (
	"context"
	"errors"
	"fmt"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

func TestAdmissionNetworkTimeoutIsRetryable(t *testing.T) {
	timeout := &net.OpError{Op: "read", Net: "tcp", Err: syscall.ETIMEDOUT}
	err := classifyAdmissionError(context.Background(), fmt.Errorf("database reply: %w", timeout))
	if !errors.Is(err, appcontrol.ErrOverloaded) || !errors.Is(err, errAdmissionTimedOut) || !errors.Is(err, errAdmissionSlowDatabase) || !errors.Is(err, timeout) || !databaseFailure(err) {
		t.Fatalf("network timeout lost retry/breaker/cause classification: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := classifyAdmissionError(ctx, timeout); got != timeout {
		t.Fatalf("cancelled request reclassified: %v", got)
	}
	other := &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	if got := classifyAdmissionError(context.Background(), other); got != other {
		t.Fatalf("non-timeout reclassified: %v", got)
	}
}

// Plan 25 F1 on the Go path (D2): another transaction holds a row every admission reads. The
// admission must come back fast with the typed retryable refusal, not wait behind the lock, and
// a later admission must succeed once the lock is gone.
func TestPgAdmissionLockStallIsAFastTypedRefusal(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	readyReplica(t, s, "f1-agent", "f1-replica", 4, time.Minute)
	gw, err := s.Join(ctx, KindGateway, "f1-gateway", "x", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	s.SetAdmissionTimeouts(AdmissionTimeouts{Lock: 150 * time.Millisecond})

	holder, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `SELECT 1 FROM app_members WHERE member_id=$1 FOR UPDATE`, gw.ID); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err = s.Admit(ctx, gw, "t", "echo", testSpec)
	elapsed := time.Since(started)
	if !errors.Is(err, appcontrol.ErrOverloaded) || !errors.Is(err, errAdmissionTimedOut) {
		t.Fatalf("stalled admission: %v", err)
	}
	if elapsed > time.Second {
		t.Fatalf("stalled admission took %s; the lock limit is 150ms", elapsed)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Admit(ctx, gw, "t", "echo", testSpec); err != nil {
		t.Fatalf("admission after the stall: %v", err)
	}
	// The limit is local to the admission's transaction: the connection keeps no lock limit.
	var setting string
	if err := s.pool.QueryRow(ctx, `SHOW lock_timeout`).Scan(&setting); err != nil || setting != "0" {
		t.Fatalf("lock_timeout leaked to the pool: %q %v", setting, err)
	}
}

func TestPgCancelledAdmissionStaysACancellation(t *testing.T) {
	s := newTestStore(t)
	readyReplica(t, s, "c-agent", "c-replica", 4, time.Minute)
	gw, err := s.Join(context.Background(), KindGateway, "c-gateway", "x", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Admit(ctx, gw, "t", "echo", testSpec); errors.Is(err, appcontrol.ErrOverloaded) || err == nil {
		t.Fatalf("cancelled admission: %v", err)
	}
}
