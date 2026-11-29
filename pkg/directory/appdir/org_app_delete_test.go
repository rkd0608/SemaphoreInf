package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// TestPgOrgAppDeleteDrainsThenConfirmsRetirement walks one app through delete with a live
// session: admission stops at once, the session finishes, the worker's stop is confirmed, and
// only then is the app marked deleted. It also checks rights, idempotency, the blocked actions
// and the repository-removal queue.
func TestPgOrgAppDeleteDrainsThenConfirmsRetirement(t *testing.T) {
	s := newOrgRolloutTestStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	owner, _, err := s.IssueLocalIdentity(ctx, "delete-owner", "delete-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	outsider, _, err := s.IssueLocalIdentity(ctx, "delete-outsider", "delete-outsider@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, owner, "delete")
	if err != nil {
		t.Fatal(err)
	}
	const app = "echo"
	raw, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := ParseLocalOrgSpec(app, raw)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeployOrgApp(ctx, owner, org.ID, app, raw, digest, nil); err != nil {
		t.Fatal(err)
	}
	dir := LocalRolloutDirectory{Store: s, App: app}
	m, err := dir.Join(ctx, KindAgent, "delete-agent", "local", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	const replica = "delete-replica"
	if _, _, ok, err := dir.ClaimSlot(ctx, m, SlotClaim{ReplicaID: replica, Host: "127.0.0.1", Port: 9876}); err != nil || !ok {
		t.Fatalf("claim worker: %v", err)
	}
	if err := dir.Transition(ctx, m, replica, StateStarting, StateReady); err != nil {
		t.Fatal(err)
	}
	g, err := NewGateway(ctx, GatewayConfig{Store: s, ID: "delete-gateway", TTL: time.Minute, QueueTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	held, err := g.Acquire(ctx, org.ID, app)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Connected(ctx, held); err != nil {
		t.Fatal(err)
	}

	// Rights: an outsider sees nothing; a deploy key cannot delete.
	if _, err := s.DeleteOrgApp(ctx, outsider, org.ID, app); !errors.Is(err, ErrNotFound) {
		t.Fatalf("outsider delete err = %v", err)
	}
	deployer, err := s.IssueOrgServiceKey(ctx, owner, org.ID, "ci", []string{OrgWriteDeploy}, 3600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteOrgApp(ctx, deployer.Token, org.ID, app); !errors.Is(err, ErrForbidden) {
		t.Fatalf("deploy key delete err = %v", err)
	}
	if status, err := s.OrgAppDeletionStatus(ctx, owner, org.ID, app); err != nil || status.Phase != "active" {
		t.Fatalf("before delete: %+v %v", status, err)
	}

	status, err := s.DeleteOrgApp(ctx, owner, org.ID, app)
	if err != nil || status.Phase != "draining" || status.OpenSessions != 1 || status.RequestedAt == nil {
		t.Fatalf("delete with a live session: %+v %v", status, err)
	}
	if _, err := s.Admit(ctx, g.member, org.ID, app, digest); !errors.Is(err, appcontrol.ErrAppSuspended) {
		t.Fatalf("admission during delete: %v", err)
	}
	if _, err := s.SetOrgAppTraffic(ctx, owner, org.ID, app, "resume"); !errors.Is(err, ErrOrgConflict) {
		t.Fatalf("resume during delete: %v", err)
	}
	spec.Session.IdleTimeoutS++
	if next, err := spec.Digest(); err == nil {
		if _, err := s.StageOrgDeployment(ctx, owner, org.ID, app, "during-delete", raw, next, nil); !errors.Is(err, ErrOrgConflict) {
			t.Fatalf("stage during delete: %v", err)
		}
	}
	again, err := s.DeleteOrgApp(ctx, owner, org.ID, app)
	if err != nil || again.Phase != "draining" || !again.RequestedAt.Equal(*status.RequestedAt) {
		t.Fatalf("repeated delete restarted the drain: %+v %v", again, err)
	}

	// The live session finishes; the worker is still there.
	if err := g.Release(ctx, held, "closed", false); err != nil {
		t.Fatal(err)
	}
	if status, err := s.DeleteOrgApp(ctx, owner, org.ID, app); err != nil || status.Phase != "cleanup_pending" {
		t.Fatalf("after the session ended: %+v %v", status, err)
	}
	if done, err := s.ReconcileOrgAppDeletions(ctx); err != nil || len(done) != 0 {
		t.Fatalf("reconcile finished a delete with a worker left: %v %v", done, err)
	}
	// The worker stops and its stop is confirmed.
	if err := dir.BeginRetirement(ctx, m, replica); err != nil {
		t.Fatal(err)
	}
	if err := dir.ConfirmStopped(ctx, m, []string{replica}); err != nil {
		t.Fatal(err)
	}
	done, err := s.ReconcileOrgAppDeletions(ctx)
	if err != nil || len(done) != 1 || done[0] != (OrgAppRef{Org: org.ID, App: app}) {
		t.Fatalf("reconcile = %v %v", done, err)
	}
	final, err := s.OrgAppDeletionStatus(ctx, owner, org.ID, app)
	if err != nil || final.Phase != "deleted" || final.DeletedAt == nil {
		t.Fatalf("final status = %+v %v", final, err)
	}
	if current, err := s.OrgApp(ctx, owner, org.ID, app); err != nil || current.State != "deleted" {
		t.Fatalf("app record = %+v %v", current.OrgAppStatus, err)
	}
	if rows := usageFor(t, s, held.SessionID); len(rows) != 1 {
		t.Fatalf("usage rows for the drained session: %+v", rows)
	}
	if _, err := s.DeployOrgApp(ctx, owner, org.ID, app, raw, digest, nil); err == nil {
		t.Fatal("a deleted app was redeployed under its old name")
	}

	// Its platform repository is queued for removal until marked done.
	pending, err := s.PendingRepositoryDeletions(ctx, 10)
	if err != nil || len(pending) != 1 || pending[0].App != app {
		t.Fatalf("pending repository deletions = %v %v", pending, err)
	}
	if err := s.RemoveRetiredRepository(ctx, pending[0], nil); err != nil {
		t.Fatal(err)
	}
	if pending, err := s.PendingRepositoryDeletions(ctx, 10); err != nil || len(pending) != 0 {
		t.Fatalf("still pending after removal: %v %v", pending, err)
	}

	events, err := s.OrgAudit(ctx, owner, org.ID)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, e := range events {
		if e.Target == app {
			counts[e.Action]++
		}
	}
	if counts["app.delete_requested"] != 1 || counts["app.deleted"] != 1 {
		t.Fatalf("audit counts = %v", counts)
	}
}

// TestPgOrgAppDeleteWithNothingRunningFinishesAtOnce: an app with no session or worker is
// deleted by the request itself.
func TestPgOrgAppDeleteWithNothingRunningFinishesAtOnce(t *testing.T) {
	s := newOrgRolloutTestStore(t)
	ctx := t.Context()
	owner, _, err := s.IssueLocalIdentity(ctx, "idle-owner", "idle-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, owner, "idle")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	fields["name"] = "idle-echo"
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := ParseLocalOrgSpec("idle-echo", data)
	if err != nil {
		t.Fatal(err)
	}
	digest, _ := spec.Digest()
	if _, err := s.DeployOrgApp(ctx, owner, org.ID, "idle-echo", data, digest, nil); err != nil {
		t.Fatal(err)
	}
	status, err := s.DeleteOrgApp(ctx, owner, org.ID, "idle-echo")
	if err != nil || status.Phase != "deleted" {
		t.Fatalf("idle delete = %+v %v", status, err)
	}
	if _, err := s.DeleteOrgApp(ctx, owner, org.ID, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing app delete err = %v", err)
	}
}
