package appdir

import (
	"errors"
	"os"
	"testing"
	"time"
)

func TestCapacityEvidenceRejectsUnboundedWindowsBeforeDB(t *testing.T) {
	now := time.Now()
	s := &Store{}
	for _, window := range [][2]time.Time{{now, now}, {now.Add(time.Second), now}, {time.Time{}, now}, {now, now.Add(25 * time.Hour)}} {
		if _, err := s.ReadCapacityEvidence(t.Context(), "org", "echo", window[0], window[1]); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid capacity window reached database")
		}
	}
}

func TestPgCapacityEvidenceKeepsAdmissionPinsAndHistoricalEpochs(t *testing.T) {
	s := newOrgRolloutTestStore(t)
	ctx := t.Context()
	key, _, err := s.IssueLocalIdentity(ctx, "capacity-owner", "capacity@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, key, "capacity")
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
	deploy, err := s.DeployOrgApp(ctx, key, org.ID, "echo", raw, digest, nil)
	if err != nil {
		t.Fatal(err)
	}
	readyReplica(t, s, "capacity-agent", "capacity-replica", 1, time.Hour)
	if _, err := s.Join(ctx, KindGateway, "capacity-gateway", "local", time.Hour); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := s.pool.Exec(ctx, `UPDATE app_replicas SET org_revision_id=$1,spec_sha256=$2,generation=2 WHERE replica_id='capacity-replica'`, deploy.ActiveRevision, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO app_sessions(session_id,tenant_id,app,replica_id,generation,gateway_id,gateway_epoch,state,admitted_at,started_at,ended_at,end_reason,org_revision_id)
VALUES ('capacity-session',$1,'echo','capacity-replica',1,'capacity-gateway',1,'ended',$2,$2,$2,'client_disconnected',$3)`, org.ID, at, deploy.ActiveRevision); err != nil {
		t.Fatal(err)
	}
	for _, epoch := range []int64{1, 2} {
		if _, err := s.pool.Exec(ctx, `INSERT INTO app_replica_timeline(replica_id,agent_epoch,generation,kind,name,at) VALUES ('capacity-replica',$1,1,'gateway_path','healthy',$2)`, epoch, at.Add(-time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	out, err := s.ReadCapacityEvidence(ctx, org.ID, "echo", at.Add(-time.Minute), at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if out.SchemaVersion != 1 || out.AppID == "" || out.SpecSHA256 != digest || out.Truncated || len(out.Sessions) != 1 || len(out.Replicas) != 1 || len(out.Events) != 2 {
		t.Fatalf("snapshot: %+v", out)
	}
	if out.Sessions[0].Generation != 1 || out.Sessions[0].RevisionID != deploy.ActiveRevision || out.Replicas[0].Generation != 2 || out.Events[1].AgentEpoch != 2 {
		t.Fatal("current generation/epoch replaced pinned history")
	}
	if _, err := s.ReadCapacityEvidence(ctx, "foreign-org", "echo", at.Add(-time.Minute), at.Add(time.Minute)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign scope: %v", err)
	}
	// A bounded response explicitly advertises that the timeline is incomplete.
	if _, err := s.pool.Exec(ctx, `INSERT INTO app_replica_timeline(replica_id,agent_epoch,generation,kind,name,at)
SELECT 'capacity-replica',1,1,'state','ready',$1 FROM generate_series(1,$2::int)`, at, capacityEventLimit); err != nil {
		t.Fatal(err)
	}
	out, err = s.ReadCapacityEvidence(ctx, org.ID, "echo", at.Add(-time.Minute), at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if !out.Truncated || len(out.Events) != capacityEventLimit {
		t.Fatal("large timeline returned as complete")
	}
}
