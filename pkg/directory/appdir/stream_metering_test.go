package appdir

import (
	"testing"
	"time"
)

// B1 (Plan 39): the durable gateway meters a streaming request from its dispatch to the replica,
// not from the commit. The start is an offset from the directory's clock, never before
// admission, so the bill carries no gateway-directory clock skew.
func TestPgConnectedSinceMetersFromDispatchBoundedByAdmission(t *testing.T) {
	tests := []struct {
		name     string
		since    time.Duration // how long before the commit the request was dispatched
		wait     time.Duration // compute between dispatch and commit, simulated by sleeping
		minUsage time.Duration
	}{
		{name: "dispatch before the first byte is billed", since: 0, wait: 400 * time.Millisecond, minUsage: 400 * time.Millisecond},
		{name: "a start before admission is clamped to admission", since: time.Hour, wait: 50 * time.Millisecond, minUsage: 50 * time.Millisecond},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newRerouteFixture(t)
			lease := f.admitDialed()
			dispatched := time.Now().Add(-tc.since)
			time.Sleep(tc.wait)
			if err := f.g.ConnectedSince(f.ctx, lease, dispatched); err != nil {
				t.Fatal(err)
			}
			if err := f.g.Release(f.ctx, lease, "closed", true); err != nil {
				t.Fatal(err)
			}
			var minutes float64
			var startedBeforeAdmission bool
			err := f.s.pool.QueryRow(f.ctx, `
SELECT u.session_minutes, u.started_at < s.admitted_at
FROM app_usage u JOIN app_sessions s USING (session_id) WHERE u.session_id=$1`, lease.SessionID).Scan(&minutes, &startedBeforeAdmission)
			if err != nil {
				t.Fatal(err)
			}
			billed := time.Duration(minutes * float64(time.Minute))
			if billed < tc.minUsage || billed > tc.minUsage+5*time.Second {
				t.Fatalf("billed %s, want at least %s and not the pre-admission hour", billed, tc.minUsage)
			}
			if startedBeforeAdmission {
				t.Fatal("usage started before the session was admitted")
			}
		})
	}
}

// Connected without a dispatch time keeps today's behaviour: the clock starts at the commit.
func TestPgConnectedStartsTheClockAtCommit(t *testing.T) {
	f := newRerouteFixture(t)
	lease := f.admitDialed()
	time.Sleep(300 * time.Millisecond)
	if err := f.g.Connected(f.ctx, lease); err != nil {
		t.Fatal(err)
	}
	if err := f.g.Release(f.ctx, lease, "closed", true); err != nil {
		t.Fatal(err)
	}
	var minutes float64
	if err := f.s.pool.QueryRow(f.ctx, `SELECT session_minutes FROM app_usage WHERE session_id=$1`, lease.SessionID).Scan(&minutes); err != nil {
		t.Fatal(err)
	}
	if billed := time.Duration(minutes * float64(time.Minute)); billed >= 300*time.Millisecond {
		t.Fatalf("Connected billed the pre-commit wait: %s", billed)
	}
}
