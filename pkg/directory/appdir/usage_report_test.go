package appdir

import (
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"
)

func TestPgOrgUsageWindowLimitsAndStableOrdering(t *testing.T) {
	s := newOrgRolloutTestStore(t)
	ctx := t.Context()
	if err := s.Migrate(ctx, "../../../infra/migrations/0016_org_usage_window.sql"); err != nil {
		t.Fatal(err)
	}
	key, _, err := s.IssueLocalIdentity(ctx, "usage-owner", "usage-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, key, "reporting")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := ParseLocalOrgSpec("echo", raw)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeployOrgApp(ctx, key, org.ID, "echo", raw, digest, nil); err != nil {
		t.Fatal(err)
	}
	readyReplica(t, s, "reporting-agent", "reporting-replica", 1, time.Minute)
	if _, err := s.Join(ctx, KindGateway, "reporting-gateway", "local", time.Minute); err != nil {
		t.Fatal(err)
	}
	ended := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	seed := func(first, last int) {
		t.Helper()
		_, err := s.pool.Exec(ctx, `
WITH fixture AS (
 INSERT INTO app_sessions (session_id,tenant_id,app,replica_id,generation,gateway_id,gateway_epoch,state,admitted_at,started_at,ended_at,end_reason)
 SELECT 'session-'||lpad(n::text,4,'0'),$1,'echo','reporting-replica',1,'reporting-gateway',1,'ended',
        $2::timestamptz-interval '1 minute',$2::timestamptz-interval '1 minute',$2,'client_disconnected'
 FROM generate_series($3::int,$4::int) n
 RETURNING session_id,tenant_id,app,replica_id,started_at,ended_at,end_reason
)
INSERT INTO app_usage (session_id,tenant_id,app,replica_id,started_at,ended_at,session_minutes,reason)
SELECT session_id,tenant_id,app,replica_id,started_at,ended_at,1,end_reason FROM fixture`, org.ID, ended, first, last)
		if err != nil {
			t.Fatal(err)
		}
	}
	seed(1, maxOrgUsageRows)
	// The window starts after every session started. Whole sessions are assigned by end time.
	report, err := s.OrgUsageWindow(ctx, key, org.ID, "echo", ended, ended.Add(time.Hour))
	if err != nil || report.SessionCount != maxOrgUsageRows || report.SessionMinutes != maxOrgUsageRows || len(report.Sessions) != maxOrgUsageRows {
		t.Fatalf("report at exact limit: count=%d minutes=%v rows=%d err=%v", report.SessionCount, report.SessionMinutes, len(report.Sessions), err)
	}
	if report.Sessions[0].SessionID != "session-0001" || report.Sessions[maxOrgUsageRows-1].SessionID != "session-1000" {
		t.Fatal("sessions with identical end times were not ordered by ID")
	}
	seed(maxOrgUsageRows+1, maxOrgUsageRows+1)
	report, err = s.OrgUsageWindow(ctx, key, org.ID, "echo", ended, ended.Add(time.Hour))
	if !errors.Is(err, ErrUsageReportTooLarge) || report.SessionCount != 0 || len(report.Sessions) != 0 {
		t.Fatalf("oversized window returned a partial report: count=%d err=%v", report.SessionCount, err)
	}
	// More than the console's old split-depth capacity, all at one timestamp.
	seed(maxOrgUsageRows+2, 6001)
	_, err = s.pool.Exec(ctx, `
INSERT INTO app_sessions (session_id,tenant_id,app,replica_id,generation,gateway_id,gateway_epoch,state,admitted_at,ended_at,end_reason)
SELECT 'diagnostic-'||lpad(n::text,4,'0'),$1,'echo','reporting-replica',1,'reporting-gateway',1,'ended',
 $2::timestamptz-interval '1 minute',$2,'handshake_failed' FROM generate_series(1,2001) n`, org.ID, ended)
	if err != nil {
		t.Fatal(err)
	}
	diagnosticSeen := map[string]bool{}
	diagnostics := 0
	seen := map[string]bool{}
	cursor := ""
	count := 0
	minutes := 0.0
	for {
		page, err := s.OrgUsageWindowPage(ctx, key, org.ID, "echo", ended, ended.Add(time.Hour), cursor)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Sessions) > maxOrgUsageRows {
			t.Fatal("unbounded page")
		}
		for _, row := range page.Sessions {
			if seen[row.SessionID] {
				t.Fatal("duplicate at timestamp boundary", row.SessionID)
			}
			seen[row.SessionID] = true
		}
		for _, row := range page.Unconnected {
			if diagnosticSeen[row.SessionID] || row.SessionMinutes != 0 {
				t.Fatal("duplicate or billed diagnostic", row)
			}
			diagnosticSeen[row.SessionID] = true
		}
		diagnostics += page.UnconnectedCount
		count += page.SessionCount
		minutes += page.SessionMinutes
		if page.NextCursor == "" {
			break
		}
		if cursor == page.NextCursor {
			t.Fatal("nonadvancing cursor")
		}
		if _, err := s.OrgUsageWindowPage(ctx, key, org.ID, "", ended, ended.Add(time.Hour), page.NextCursor); !errors.Is(err, ErrUsageWindowInvalid) {
			t.Fatal("cursor escaped app scope", err)
		}
		cursor = page.NextCursor
	}
	if count != 6001 || len(seen) != 6001 || minutes != 6001 {
		t.Fatal("lost rows", count, len(seen), minutes)
	}

	if diagnostics != 2001 || len(diagnosticSeen) != 2001 {
		t.Fatal("lost diagnostics", diagnostics, len(diagnosticSeen))
	}

}

// OPS-01: every settled record carries its organization and revision; sessions that never
// connected are reported as zero-minute diagnostics outside the totals; repeated sweeps and a
// replayed settlement leave the export byte-identical.
func TestPgUsageExportCarriesRevisionDiagnosticsAndIsIdempotent(t *testing.T) {
	s := newOrgRolloutTestStore(t)
	ctx := t.Context()
	if err := s.Migrate(ctx, "../../../infra/migrations/0016_org_usage_window.sql", "../../../infra/migrations/0017_app_session_grants.sql", "../../../infra/migrations/0108_realtime_grants.sql",
		"../../../infra/migrations/0041_usage_export.sql"); err != nil {
		t.Fatal(err)
	}
	key, _, err := s.IssueLocalIdentity(ctx, "export-owner", "export-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, key, "export")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := ParseLocalOrgSpec("echo", raw)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	deployed, err := s.DeployOrgApp(ctx, key, org.ID, "echo", raw, digest, nil)
	if err != nil {
		t.Fatal(err)
	}
	revision := deployed.ActiveRevision
	readyReplica(t, s, "export-agent", "export-replica", 3, time.Hour)
	if _, err := s.pool.Exec(ctx, `UPDATE app_replicas SET org_revision_id=$1 WHERE replica_id='export-replica'`, revision); err != nil {
		t.Fatal(err)
	}
	// A gateway whose lease lapses leaves one connected session open; one other admission never
	// connected and ended as a failed handshake.
	gw, err := s.Join(ctx, KindGateway, "export-gateway", "local", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Microsecond)
	if _, err := s.pool.Exec(ctx, `
INSERT INTO app_sessions (session_id,tenant_id,app,replica_id,generation,gateway_id,gateway_epoch,state,admitted_at,started_at,ended_at,end_reason,org_revision_id)
VALUES ('export-open',$1,'echo','export-replica',1,$2,$3,'connected',$4,$4,NULL,NULL,$5),
       ('export-unconnected',$1,'echo','export-replica',1,$2,$3,'ended',$4,NULL,$4::timestamptz+interval '2 seconds','handshake_failed',$5)`,
		org.ID, gw.ID, gw.Epoch, start, revision); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE app_replicas SET held=1 WHERE replica_id='export-replica'`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond) // the gateway's lease lapses
	if result, err := s.Sweep(ctx); err != nil || result.GatewayLost != 1 {
		t.Fatalf("first sweep: %+v %v", result, err)
	}
	from, to := start.Add(-time.Minute), time.Now().Add(time.Minute).UTC().Truncate(time.Microsecond)
	export := func() []byte {
		t.Helper()
		report, err := s.OrgUsageWindow(ctx, key, org.ID, "", from, to)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	first := export()
	report, err := s.OrgUsageWindow(ctx, key, org.ID, "", from, to)
	if err != nil {
		t.Fatal(err)
	}
	if report.SessionCount != 1 || len(report.Sessions) != 1 {
		t.Fatalf("settled sessions: %+v", report)
	}
	settled := report.Sessions[0]
	if settled.SessionID != "export-open" || settled.OrgID != org.ID || settled.Revision != revision || settled.ReplicaID != "export-replica" ||
		settled.EndReason != "gateway_lost" || settled.SessionMinutes <= 0 {
		t.Fatalf("settled record: %+v", settled)
	}
	if report.UnconnectedCount != 1 || len(report.Unconnected) != 1 {
		t.Fatalf("unconnected diagnostics: %+v", report.Unconnected)
	}
	if u := report.Unconnected[0]; u.SessionID != "export-unconnected" || u.Revision != revision || u.EndReason != "handshake_failed" ||
		u.SessionMinutes != 0 || !u.AdmittedAt.Equal(start) {
		t.Fatalf("unconnected record: %+v", u)
	}
	if report.SessionMinutes != settled.SessionMinutes {
		t.Fatalf("an unconnected session entered the totals: %v", report.SessionMinutes)
	}
	// A second sweep settles nothing, and replaying the settlement insert changes nothing.
	if result, err := s.Sweep(ctx); err != nil || result.GatewayLost != 0 || result.ReplicaLost != 0 {
		t.Fatalf("repeated sweep: %+v %v", result, err)
	}
	if _, err := s.pool.Exec(ctx, `
INSERT INTO app_usage (session_id, tenant_id, app, replica_id, started_at, ended_at, session_minutes, reason)
SELECT session_id, tenant_id, app, replica_id, started_at, ended_at, EXTRACT(EPOCH FROM (ended_at - started_at)) / 60.0, end_reason
FROM app_sessions WHERE started_at IS NOT NULL AND state='ended'
ON CONFLICT (session_id) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if again := export(); string(again) != string(first) {
		t.Fatalf("export changed after a repeated sweep and replay:\n%s\n%s", first, again)
	}
}
