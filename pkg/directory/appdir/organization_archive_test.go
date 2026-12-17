package appdir

import (
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"
)

func TestPgOrganizationArchiveWaitsForConfirmedCleanup(t *testing.T) {
	s := newOrgRolloutTestStore(t)
	ctx := t.Context()
	if err := s.Migrate(ctx, "../../../infra/migrations/0017_app_session_grants.sql", "../../../infra/migrations/0108_realtime_grants.sql", "../../../infra/migrations/0023_app_session_duration_policy.sql", "../../../infra/migrations/0020_app_invitation_lifecycle.sql"); err != nil {
		t.Fatal(err)
	}
	owner, _, err := s.IssueLocalIdentity(ctx, "archive-owner", "archive-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, owner, "Archive team")
	if err != nil {
		t.Fatal(err)
	}
	invitee, _, err := s.IssueLocalIdentity(ctx, "archive-invitee", "archive-invitee@example.test")
	if err != nil {
		t.Fatal(err)
	}
	invite, err := s.InviteOrgMember(ctx, owner, org.ID, "archive-invitee@example.test", "viewer")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	deploy := func(name string) (json.RawMessage, string) {
		t.Helper()
		spec, err := ParseLocalOrgSpec("echo", raw)
		if err != nil {
			t.Fatal(err)
		}
		spec.Name = name
		encoded, err := json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		digest, err := spec.Digest()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.DeployOrgApp(ctx, owner, org.ID, name, encoded, digest, nil); err != nil {
			t.Fatal(err)
		}
		return encoded, digest
	}
	_, digest := deploy("echo")
	second, secondDigest := deploy("second-echo")
	staged, err := s.StageOrgDeployment(ctx, owner, org.ID, "second-echo", "archive-candidate", second, secondDigest, nil)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := s.IssueOrgAppSessionKey(ctx, owner, org.ID, "echo", "archive-issuer", 60)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.IssueSessionGrant(ctx, issuer.Token, org.ID, "echo", 10); err != nil {
		t.Fatal(err)
	}
	dir := LocalRolloutDirectory{Store: s, App: "echo"}
	join := func() Member {
		t.Helper()
		member, err := dir.Join(ctx, KindAgent, "archive-agent", "local", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return member
	}
	member := join()
	if _, _, ok, err := dir.ClaimSlot(ctx, member, SlotClaim{ReplicaID: "archive-replica", Host: "127.0.0.1", Port: 9876}); err != nil || !ok {
		t.Fatalf("claim: %t %v", ok, err)
	}
	if _, err := s.pool.Exec(ctx, `
INSERT INTO app_allocations (allocation_id,cluster,app,spec_sha256,state,controller_id,controller_epoch)
VALUES ('archive-unknown','fixture','echo',$1,'unknown','fixture-controller',1)`, digest); err != nil {
		t.Fatal(err)
	}
	status, err := s.ArchiveOrganization(ctx, owner, org.ID)
	if err != nil || status.Phase != "cleanup_pending" || status.UnreleasedReplicas != 1 || status.OpenAllocations != 1 {
		t.Fatalf("archive with unresolved resources: %+v %v", status, err)
	}
	if _, err := s.IssueSessionGrant(ctx, issuer.Token, org.ID, "echo", 10); !errors.Is(err, ErrOrgArchiving) {
		t.Fatalf("grant issuance continued during archive: %v", err)
	}
	if _, err := s.RedeemOrgInvite(ctx, invitee, org.ID, invite.Token); !errors.Is(err, ErrNotFound) {
		t.Fatalf("invite remained usable during archive: %v", err)
	}
	if _, err := s.OrgArchiveStatus(ctx, invitee, org.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("non-member could see archive status: %v", err)
	}
	if op, err := s.OrgDeployment(ctx, owner, org.ID, "second-echo", staged.ID); err != nil || op.State != "cancelled" {
		t.Fatalf("staged rollout survived archive request: %+v %v", op, err)
	}
	secondDir := LocalRolloutDirectory{Store: s, App: "second-echo"}
	if _, _, ok, err := secondDir.ClaimSlot(ctx, member, SlotClaim{ReplicaID: "unexpected", Host: "127.0.0.1", Port: 9877}); err != nil || ok {
		t.Fatalf("second app started during archive: %t %v", ok, err)
	}
	newMember := join()
	check := func(phase string, replicas, allocations int) {
		t.Helper()
		if err := s.ReconcileOrgArchives(ctx); err != nil {
			t.Fatal(err)
		}
		status, err := s.OrgArchiveStatus(ctx, owner, org.ID)
		if err != nil || status.Phase != phase || status.UnreleasedReplicas != replicas || status.OpenAllocations != allocations {
			t.Fatalf("archive status: %+v %v", status, err)
		}
	}
	check("cleanup_pending", 1, 1)
	if err := dir.ConfirmReaped(ctx, newMember); err != nil {
		t.Fatal(err)
	}
	check("cleanup_pending", 0, 1)
	if _, err := s.pool.Exec(ctx, "UPDATE app_allocations SET state='terminating' WHERE allocation_id='archive-unknown'"); err != nil {
		t.Fatal(err)
	}
	check("cleanup_pending", 0, 1)
	if _, err := s.pool.Exec(ctx, "UPDATE app_allocations SET state='terminated' WHERE allocation_id='archive-unknown'"); err != nil {
		t.Fatal(err)
	}
	check("archived", 0, 0)
	check("archived", 0, 0)
	if orgs, err := s.Organizations(ctx, owner); err != nil || len(orgs) != 1 || orgs[0].State != "archived" {
		t.Fatalf("archived organization disappeared from list: %+v %v", orgs, err)
	}
	for _, app := range []string{"echo", "second-echo"} {
		if rec, err := s.OrgApp(ctx, owner, org.ID, app); err != nil || rec.State != "deleted" {
			t.Fatalf("archived app status: %+v %v", rec, err)
		}
	}
	// The archive queues every app's platform repository for removal (Plan 26 J3c gap).
	pending, err := s.PendingRepositoryDeletions(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	queued := map[string]bool{}
	for _, ref := range pending {
		if ref.Org == org.ID {
			queued[ref.App] = true
		}
	}
	if !queued["echo"] || !queued["second-echo"] {
		t.Fatalf("archived apps' repositories not queued for removal: %+v", pending)
	}
	events, err := s.OrgAudit(ctx, owner, org.ID)
	if err != nil {
		t.Fatal(err)
	}
	actions := map[string]int{}
	for _, event := range events {
		actions[event.Action]++
	}
	if actions["organization.archive_requested"] != 1 || actions["organization.archived"] != 1 {
		t.Fatalf("archive audit: %v", actions)
	}
	if err := s.RevokeOrgServiceKey(ctx, owner, org.ID, issuer.ID); err != nil {
		t.Fatalf("cannot revoke archived organization's key: %v", err)
	}
	empty, err := s.CreateOrganization(ctx, owner, "Empty team")
	if err != nil {
		t.Fatal(err)
	}
	if status, err := s.ArchiveOrganization(ctx, owner, empty.ID); err != nil || status.Phase != "archived" {
		t.Fatalf("empty organization did not archive immediately: %+v %v", status, err)
	}
}
