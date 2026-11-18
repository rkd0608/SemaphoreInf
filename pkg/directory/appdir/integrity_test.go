package appdir

import (
	"context"
	"errors"
	"testing"
	"time"
)

// The integrity read is what every environment checks after load or a fault: no session left
// open, no slot left held, and no provider resource owned by two live allocations. It is an
// operator read, so the same checks run where the database is not reachable (Plan 20 phase 5).
func TestPgPlatformIntegrityCountsWhatIsLeftOpen(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	f := newWebRTCFixture(t, ctx, "webrtc", nil)
	if got, err := f.s.PlatformIntegrity(ctx); err != nil || got != (PlatformIntegrity{}) {
		t.Fatalf("clean platform: %+v %v", got, err)
	}
	if _, err := f.a.CreateWebRTCSession(ctx, f.grant(t, ctx), f.app); err != nil {
		t.Fatal(err)
	}
	for i, ref := range []string{"shared", "shared", "alone"} {
		if _, err := f.s.pool.Exec(ctx, `INSERT INTO app_allocations
			(allocation_id, cluster, app, spec_sha256, provider_ref, state, controller_id, controller_epoch, release_reason)
			VALUES ($1, 'integrity', 'echo', 'x', $2, 'running', 'c', 1, $3)`,
			"alloc-integrity-"+string(rune('a'+i)), ref, map[bool]string{true: "dead"}[i == 2]); err != nil {
			t.Fatal(err)
		}
	}
	got, err := f.s.PlatformIntegrity(ctx)
	if err != nil || got.OpenSessions != 1 || got.HeldSlots != 1 || got.DuplicateLiveRefs != 1 {
		t.Fatalf("integrity after an admission and a shared ref: %+v %v", got, err)
	}
	rows, err := f.s.AllocationTimeline(context.WithoutCancel(ctx), "integrity")
	if err != nil || len(rows) != 3 || rows[2].ReleaseReason != "dead" || rows[0].ReleaseReason != "" {
		t.Fatalf("allocation timeline release reasons: %+v %v", rows, err)
	}
}

// Statement statistics are an operator read too, so a database the harness cannot reach
// (RDS) still reports its slowest statements. Without pg_stat_statements the read says so.
func TestPgDatabaseStatementsReportOrSayUnavailable(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	f := newWebRTCFixture(t, ctx, "webrtc", nil)
	if err := f.s.ResetDatabaseStatements(ctx); errors.Is(err, ErrStatementsUnavailable) {
		if _, err := f.s.DatabaseStatements(ctx, 5); !errors.Is(err, ErrStatementsUnavailable) {
			t.Fatalf("statements without the extension: %v", err)
		}
		t.Log("pg_stat_statements not loaded: unavailable path checked")
		return
	} else if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.PlatformIntegrity(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := f.s.DatabaseStatements(ctx, 5)
	if err != nil || len(rows) == 0 || len(rows) > 5 || rows[0].Calls < 1 || rows[0].Query == "" {
		t.Fatalf("statements after a query: %+v %v", rows, err)
	}
	t.Logf("pg_stat_statements available: top statement %d calls", rows[0].Calls)
}
