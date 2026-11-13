package appdir

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

func TestPgInterruptedLocalStartupRetainsCheckpointAfterReap(t *testing.T) {
	s := newOrgRolloutTestStore(t)
	ctx := t.Context()
	key, _, err := s.IssueLocalIdentity(ctx, "startup-owner", "startup-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, key, "startup report")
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
	baseline, err := s.DeployOrgApp(ctx, key, org.ID, spec.Name, raw, digest, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := LocalRolloutDirectory{Store: s, App: spec.Name}
	member, err := dir.Join(ctx, KindAgent, "startup-agent", "local", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	claim := func(m Member, id string) {
		t.Helper()
		_, _, ok, err := dir.ClaimSlot(ctx, m, SlotClaim{ReplicaID: id, Host: "127.0.0.1", Port: 9876})
		if err != nil || !ok {
			t.Fatalf("claim %s: %t, %v", id, ok, err)
		}
	}
	claim(member, "serving")
	if err := dir.Transition(ctx, member, "serving", StateStarting, StateReady); err != nil {
		t.Fatal(err)
	}
	op, err := s.StageOrgDeployment(ctx, key, org.ID, spec.Name, "interrupted", raw, digest, nil)
	if err != nil {
		t.Fatal(err)
	}
	claim(member, "interrupted-start")
	if err := dir.RecordStartupPhase(ctx, member, "interrupted-start", appcontrol.StartupMount); err != nil {
		t.Fatal(err)
	}
	// A new incarnation fences and settles the old one without a failure write from its process.
	next, err := dir.Join(ctx, KindAgent, member.ID, "local", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := dir.RecordStartupFailure(ctx, member, "interrupted-start", StartupFailureWrite{Reason: "phase_failed", Tail: "stale"}); !errors.Is(err, ErrFenced) {
		t.Fatalf("previous epoch could still write the startup result: %v", err)
	}
	if err := dir.ConfirmReaped(ctx, next); err != nil {
		t.Fatal(err)
	}
	claim(next, "serving-after-rejoin")
	status, err := s.OrgDeployment(ctx, key, org.ID, spec.Name, op.ID)
	if err != nil || status.State != "failed" || status.StartupFailure == nil ||
		status.StartupFailure.Phase != appcontrol.StartupMount || status.StartupFailure.Reason != "worker_lost" ||
		status.StartupFailure.ReplicaID != "interrupted-start" || status.StartupFailure.FailedAt.IsZero() {
		t.Fatalf("interrupted startup report: %+v, %v", status, err)
	}
	log, err := s.OrgRevisionStartupLog(ctx, key, org.ID, spec.Name, op.RevisionID)
	if err != nil || log.StartupFailure != *status.StartupFailure || log.Tail != "" {
		t.Fatalf("interrupted startup log: %+v, %v", log, err)
	}
	current, err := s.OrgApp(ctx, key, org.ID, spec.Name)
	if err != nil || current.ActiveRevision != baseline.ActiveRevision || current.DesiredRevision != baseline.ActiveRevision {
		t.Fatalf("lost candidate was left desired: %+v, %v", current, err)
	}
	if _, err := s.OrgRevisionStartupLog(ctx, key, org.ID, spec.Name, baseline.ActiveRevision); !errors.Is(err, ErrNotFound) {
		t.Fatalf("loss of a previously ready replica was classified as startup failure: %v", err)
	}
}
