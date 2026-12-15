package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// The barrier is after held++ but before session INSERT. It proves rollback of
// speculative writes, rather than terminating an idle connection by accident.
func admissionWriteBarrier(t *testing.T, s *Store) *pgx.Conn {
	t.Helper()
	ctx := t.Context()
	c, err := pgx.ConnectConfig(ctx, s.pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	if _, err := c.Exec(ctx, `SELECT pg_advisory_lock(731139)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `CREATE FUNCTION admission_test_barrier() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_advisory_xact_lock(731139); RETURN NEW; END $$;
CREATE TRIGGER admission_test_barrier BEFORE INSERT ON app_sessions FOR EACH ROW EXECUTE FUNCTION admission_test_barrier()`); err != nil {
		t.Fatal(err)
	}
	return c
}

func waitAdmissionBarrier(t *testing.T, s *Store) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var pid int
		err := s.pool.QueryRow(t.Context(), `SELECT pid FROM pg_stat_activity WHERE datname=current_database() AND wait_event='advisory' AND query LIKE '%sema_admit_v1%' AND pid<>pg_backend_pid()`).Scan(&pid)
		if err == nil {
			return pid
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("admission never reached the post-hold barrier")
	return 0
}

func TestPgFunctionAdmissionBackendKilledAfterHold(t *testing.T) {
	f := functionFixture(t)
	ctx := t.Context()
	// A deliberately long database timeout lets the observer terminate the exact backend.
	f.s.SetAdmissionTimeouts(AdmissionTimeouts{Lock: 10 * time.Second, Statement: 15 * time.Second})
	barrier := admissionWriteBarrier(t, f.s)
	claim, err := f.a.grantClaim(ctx, f.grant(t, ctx), f.app)
	if err != nil {
		t.Fatal(err)
	}
	claim.queueUntil = time.Now().Add(time.Minute)
	rec, _, err := f.a.cachedServingApp(ctx, f.org, f.app)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := f.s.admit(ctx, f.a.member, f.org, f.app, rec.SpecSHA256, true, claim); done <- err }()
	pid := waitAdmissionBarrier(t, f.s)
	var terminated bool
	if err := f.s.pool.QueryRow(ctx, `SELECT pg_terminate_backend($1)`, pid).Scan(&terminated); err != nil || !terminated {
		t.Fatal(err, terminated)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("terminated transaction reported success")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("terminated call did not return")
	}
	if _, err := barrier.Exec(ctx, `SELECT pg_advisory_unlock(731139)`); err != nil {
		t.Fatal(err)
	}
	var held, sessions, consumed int
	if err := f.s.pool.QueryRow(ctx, `SELECT held,(SELECT count(*) FROM app_sessions),(SELECT count(*) FROM app_session_grants WHERE session_id IS NOT NULL) FROM app_replicas WHERE replica_id=$1`, f.replica).Scan(&held, &sessions, &consumed); err != nil {
		t.Fatal(err)
	}
	if held != 0 || sessions != 0 || consumed != 0 {
		t.Fatal("partial writes survived backend termination", held, sessions, consumed)
	}
	first, err := f.s.admit(ctx, f.a.member, f.org, f.app, rec.SpecSHA256, true, claim)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := f.s.admit(ctx, f.a.member, f.org, f.app, rec.SpecSHA256, true, claim)
	if err != nil || retry.SessionID != first.SessionID {
		t.Fatal("retry duplicated claim", err)
	}
}

func TestPgFunctionAdmissionRegistryStallThirtySeconds(t *testing.T) {
	f := functionFixture(t)
	ctx := t.Context()
	f.s.SetAdmissionTimeouts(AdmissionTimeouts{Lock: 150 * time.Millisecond, Statement: time.Second})
	rec, _, err := f.a.cachedServingApp(ctx, f.org, f.app)
	if err != nil {
		t.Fatal(err)
	}
	claims := make([]*grantClaim, 24)
	for i := range claims {
		claims[i], err = f.a.grantClaim(ctx, f.grant(t, ctx), f.app)
		if err != nil {
			t.Fatal(err)
		}
		claims[i].queueUntil = time.Now().Add(time.Minute)
	}
	tx, err := f.s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	// The fault actor is deliberately outside the platform's 5-second idle
	// transaction guard. Keep that production guard unchanged on service pools.
	if _, err := tx.Exec(ctx, `SET LOCAL idle_in_transaction_session_timeout='40s'`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT app FROM app_registry WHERE app=$1 FOR UPDATE`, f.app); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	done := make(chan error, len(claims))
	for _, claim := range claims {
		go func() { _, err := f.s.admit(ctx, f.a.member, f.org, f.app, rec.SpecSHA256, true, claim); done <- err }()
	}
	for range claims {
		select {
		case err := <-done:
			if !errors.Is(err, appcontrol.ErrOverloaded) {
				t.Fatalf("stall did not refuse retryably: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("admission pool exhausted behind registry lock")
		}
	}
	if time.Since(started) > 2*time.Second {
		t.Fatal("contending admissions exceeded bound")
	}
	var one int
	if err := f.s.pool.QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil {
		t.Fatal("pool unavailable after refusal", err)
	}
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-time.After(time.Until(started.Add(30 * time.Second))):
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.admit(ctx, f.a.member, f.org, f.app, rec.SpecSHA256, true, claims[0]); err != nil {
		t.Fatal("admission did not recover after lock released", err)
	}
}

type admissionChildConfig struct{ DSN, App, First, Second string }

func TestAdmissionFaultChild(t *testing.T) {
	if os.Getenv("SEMA_ADMISSION_FAULT_CHILD") != "1" {
		t.Skip("subprocess helper")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	decoder := json.NewDecoder(os.Stdin)
	var cfg admissionChildConfig
	if err := decoder.Decode(&cfg); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, cfg.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SetAdmissionMode("function"); err != nil {
		t.Fatal(err)
	}
	s.SetAdmissionTimeouts(AdmissionTimeouts{Lock: 10 * time.Second, Statement: 15 * time.Second})
	g, err := NewGateway(ctx, GatewayConfig{Store: s, ID: "process-fault", TTL: 2 * time.Second, SessionGrants: true})
	if err != nil {
		t.Fatal(err)
	}
	first, err := g.AcquireGrant(ctx, cfg.First, cfg.App)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(first); err != nil {
		t.Fatal(err)
	}
	var proceed bool
	if err := decoder.Decode(&proceed); err != nil || !proceed {
		t.Fatal("missing parent barrier", err)
	}
	_, err = g.AcquireGrant(ctx, cfg.Second, cfg.App)
	t.Fatalf("parent should kill this process during admission: %v", err)
}

func TestPgFunctionAdmissionGatewayProcessKilledAfterHold(t *testing.T) {
	f := functionFixture(t)
	ctx := t.Context()
	if _, err := f.s.pool.Exec(ctx, `UPDATE app_replicas SET capacity=4 WHERE replica_id=$1`, f.replica); err != nil {
		t.Fatal(err)
	}
	first, second := f.grant(t, ctx), f.grant(t, ctx)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAdmissionFaultChild$")
	cmd.Env = append(os.Environ(), "SEMA_ADMISSION_FAULT_CHILD=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	defer func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		if !waited {
			_ = cmd.Wait()
		}
	}()
	encoder := json.NewEncoder(stdin)
	if err := encoder.Encode(admissionChildConfig{f.s.pool.Config().ConnString(), f.app, first, second}); err != nil {
		t.Fatal(err)
	}
	var lease appcontrol.Lease
	if err := json.NewDecoder(stdout).Decode(&lease); err != nil {
		t.Fatal("child first admission", err)
	}
	barrier := admissionWriteBarrier(t, f.s)
	if err := encoder.Encode(true); err != nil {
		t.Fatal(err)
	}
	_ = waitAdmissionBarrier(t, f.s)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("child was not killed")
	}
	waited = true
	if _, err := barrier.Exec(ctx, `SELECT pg_advisory_unlock(731139)`); err != nil {
		t.Fatal(err)
	}
	// Wait for the actual lease expiry; do not repair the database in the oracle.
	time.Sleep(2100 * time.Millisecond)
	if _, err := f.s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	var held, live, count, consumed int
	if err := f.s.pool.QueryRow(ctx, `SELECT held,(SELECT count(*) FROM app_sessions WHERE state<>'ended'),(SELECT count(*) FROM app_sessions),(SELECT count(*) FROM app_session_grants WHERE session_id IS NOT NULL) FROM app_replicas WHERE replica_id=$1`, f.replica).Scan(&held, &live, &count, &consumed); err != nil {
		t.Fatal(err)
	}
	// Killing the client does not cancel a server transaction instantly. The
	// interrupted call may commit after the barrier lifts; sweep must settle
	// either outcome, with exactly one grant per committed session.
	if held != 0 || live != 0 || count < 1 || count > 2 || consumed != count {
		t.Fatal("killed process leaked writes or sweep holds", held, live, count, consumed)
	}
	if lease.SessionID == "" {
		t.Fatal("first admission did not exercise a committed hold")
	}
}
