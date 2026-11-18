package directory

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// PgLedger runs the SAME invariant exerciser as MemLedger against real Postgres
// (make dev first; SEMA_TEST_PG picks the DSN). Skips cleanly when unset so unit-only
// environments (and languages without docker) stay green; CI sets the env against a
// postgres:16 service container.
// provLedger provisions the FK target sessions row before first TryBump (test-only shim).
// Production owns this in the create-session flow (Wave 2); unknown-session stays unknown there.
type provLedger struct {
	inner Ledger
	pool  *pgxpool.Pool
}

func (w *provLedger) TryBump(ctx context.Context, sessionID string, expectedEpoch uint64, reason EpochReason, ownerAgent, ownerRunner string, now time.Time) (Epoch, error) {
	if _, err := w.pool.Exec(ctx, sessionFixtureSQL, sessionID); err != nil {
		return Epoch{}, fmt.Errorf("provision session: %w", err)
	}
	return w.inner.TryBump(ctx, sessionID, expectedEpoch, reason, ownerAgent, ownerRunner, now)
}

func (w *provLedger) Heartbeat(ctx context.Context, sessionID, ownerRunner string, now time.Time) error {
	return w.inner.Heartbeat(ctx, sessionID, ownerRunner, now)
}

func (w *provLedger) Current(ctx context.Context, sessionID string) (Epoch, error) {
	return w.inner.Current(ctx, sessionID)
}

func (w *provLedger) SweepExpired(ctx context.Context, now time.Time) ([]Epoch, error) {
	return w.inner.SweepExpired(ctx, now)
}

const sessionFixtureSQL = `
INSERT INTO sessions (id, tenant_id, model_revision, slo_profile, memory_policy, price_list_version, status)
VALUES ($1, 'test-tenant', 'test-model@rev0', 'latency-250ms', 'balanced', 1, 'ACTIVE')
ON CONFLICT (id) DO NOTHING
`

func TestPgLedgerSemantics(t *testing.T) {
	dsn := os.Getenv("SEMA_TEST_PG")
	if dsn == "" {
		t.Skip("SEMA_TEST_PG not set — integration path skipped (make dev && make test-pg to run)")
	}

	ctx := context.Background()
	pool, ledger, cleanup := newTestPg(t, ctx, dsn)
	defer cleanup()

	clk := newStepClock(time.Now())
	testLedgerSemantics(t, ctx, &provLedger{inner: ledger, pool: pool}, clk, fmt.Sprintf("pg%d-", time.Now().UnixNano()))
}

func newTestPg(t *testing.T, ctx context.Context, dsn string) (*pgxpool.Pool, Ledger, func()) {
	t.Helper()

	l, err := NewPgLedger(ctx, dsn, DefaultLeaseTTL)
	if err != nil {
		t.Fatalf("open pg ledger: %v", err)
	}

	if err := applyMigrations(ctx, l.pool); err != nil {
		l.Close()
		t.Fatalf("migrations: %v", err)
	}

	cleanup := func() {
		_, _ = l.pool.Exec(ctx,
			"TRUNCATE sessions, session_epochs, session_events, metering_ticks, activation_fleet CASCADE")
		l.Close()
	}
	return l.pool, l, cleanup
}

// applyMigrations applies versioned SQL files (0001+). Splitter is comment-aware because
// migration comments may contain semicolons (they do). Policy per migrations header:
// statements are CREATE/INDEX only — no function bodies, no dollar-quoting, no string
// literals containing ';' — so line-granular parsing is sound (comment-only lines are
// never executable). Replace with a real migration tool (goose/golang-migrate) at Wave 2
// when migrations gain atoms beyond DDL.
func applyMigrations(ctx context.Context, pool *pgxpool.Pool) error {
	for _, name := range []string{"0001_sessions_init.sql", "0002_activation.sql", "0003_checkpoints.sql"} {
		sqlBytes, err := os.ReadFile("../../infra/migrations/" + name)
		if err != nil {
			return fmt.Errorf("read migration: %w", err)
		}
		for _, stmt := range splitSQLStatements(string(sqlBytes)) {
			if _, err := pool.Exec(ctx, stmt); err != nil {
				return fmt.Errorf("apply stmt %q: %w", firstLine(stmt), err)
			}
		}
	}

	return nil
}

// splitSQLStatements: strip inline `--` comments (policy: DDL-simple migrations, no '--'
// inside quoted literals), drop comment-only lines, and treat the first `;` on an SQL line
// as the statement terminator.
func splitSQLStatements(content string) []string {
	var stmts []string
	var buf []string
	for _, line := range strings.Split(content, "\n") {
		if idx := strings.Index(line, "--"); idx >= 0 {
			line = line[:idx] // cut inline comment — comments may contain ';' (they do)
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		buf = append(buf, line)
		if strings.Contains(line, ";") {
			if s := strings.Join(buf, "\n"); strings.TrimSpace(s) != "" {
				stmts = append(stmts, s)
			}
			buf = nil
		}
	}
	if s := strings.TrimSpace(strings.Join(buf, "\n")); s != "" {
		stmts = append(stmts, s)
	}
	return stmts
}

func firstLine(s string) string {
	for _, ln := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(ln); t != "" {
			return t
		}
	}
	return s
}
