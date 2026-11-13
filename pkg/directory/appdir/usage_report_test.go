package appdir

import (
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
}
