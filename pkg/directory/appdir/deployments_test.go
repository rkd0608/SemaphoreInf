package appdir

import (
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"
)

func newOrgRolloutTestStore(t *testing.T) *Store {
	t.Helper()
	s := newTestStore(t)
	const migrations = "../../../infra/migrations/"
	if err := s.Migrate(t.Context(), migrations+"0010_app_organizations.sql", migrations+"0019_app_organization_archive.sql", migrations+"0021_app_service_key_rotation_audit.sql", migrations+"0022_app_service_key_permissions.sql", migrations+"0011_app_deployment_revisions.sql", migrations+"0074_org_app_delete.sql", migrations+"0075_service_key_creator.sql", migrations+"0076_org_registry_limit.sql", migrations+"0077_app_incarnations.sql", migrations+"0024_app_revision_image_identity.sql",
		migrations+"0012_local_rollout_workers.sql", migrations+"0030_app_replica_ingress.sql", migrations+"0056_session_reroute.sql", migrations+"0059_event_outbox.sql", migrations+"0060_console_reads.sql", migrations+"0061_event_stream.sql", migrations+"0062_app_log_batches.sql", migrations+"0064_session_measures.sql", migrations+"0025_local_startup_reports.sql", migrations+"0013_local_rollback.sql", migrations+"0014_local_traffic_controls.sql", migrations+"0035_replica_timeline.sql", migrations+"0039_app_output_opt_in.sql", migrations+"0040_recycle_failure_reports.sql",
		migrations+"0017_app_session_grants.sql", migrations+"0108_realtime_grants.sql", migrations+"0023_app_session_duration_policy.sql", migrations+"0042_org_queue_limits.sql"); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPgRollbackRechecksHistoricalSecretVersion(t *testing.T) {
	s := newOrgRolloutTestStore(t)
	ctx := t.Context()
	key, _, err := s.IssueLocalIdentity(ctx, "rollback-owner", "rollback-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, key, "rollback")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	const app = "echo"
	spec, err := ParseLocalOrgSpec(app, raw)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	secret, err := s.CreateOrgSecretVersion(ctx, key, org.ID, app, "token", func(OrgSecretVersion) ([]byte, error) {
		return []byte("fixture"), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := s.DeployOrgApp(ctx, key, org.ID, app, raw, digest, []string{secret.ID})
	if err != nil {
		t.Fatal(err)
	}
	spec.Session.IdleTimeoutS++
	nextSpec, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	nextDigest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	next, err := s.StageOrgDeployment(ctx, key, org.ID, app, "next", nextSpec, nextDigest, nil)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := s.Join(ctx, KindAgent, "rollback-agent", "local", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	directory := LocalRolloutDirectory{Store: s, App: app}
	ready := func(id string) {
		t.Helper()
		_, _, ok, err := directory.ClaimSlot(ctx, agent, SlotClaim{ReplicaID: id, Host: "127.0.0.1", Port: 9876})
		if err != nil || !ok {
			t.Fatalf("claim %s: %v", id, err)
		}
		if err := directory.Transition(ctx, agent, id, StateStarting, StateReady); err != nil {
			t.Fatal(err)
		}
	}
	ready("baseline")
	ready("next")
	if _, err := s.PromoteOrgDeployment(ctx, key, org.ID, app, next.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Transition(ctx, agent, "baseline", StateReady, StateRemoved); err != nil {
		t.Fatal(err)
	}
	deployOnly, err := s.IssueOrgServiceKey(ctx, key, org.ID, "deploy", []string{OrgWriteDeploy}, 60)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.StageOrgRollback(ctx, deployOnly.Token, org.ID, app, "restricted", baseline.ActiveRevision); !errors.Is(err, ErrForbidden) {
		t.Fatalf("rollback restored a historical binding without secrets:bind: %v", err)
	}
	rollback, err := s.StageOrgRollback(ctx, key, org.ID, app, "rollback", baseline.ActiveRevision)
	if err != nil {
		t.Fatal(err)
	}
	if revision, err := s.OrgRevision(ctx, key, org.ID, app, rollback.RevisionID); err != nil || revision.SpecSHA256 != digest {
		t.Fatalf("rollback staged the wrong spec: %+v, %v", revision, err)
	}
	ready("rollback")
	if _, err := s.pool.Exec(ctx, "UPDATE app_org_secret_versions SET disabled_at=now() WHERE version_id=$1", secret.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PromoteOrgDeployment(ctx, key, org.ID, app, rollback.ID); !errors.Is(err, ErrRevisionSecretsUnavailable) {
		t.Fatalf("promotion accepted a disabled reference: %v", err)
	}
	if _, err := s.StageOrgRollback(ctx, key, org.ID, app, "fresh-rollback", baseline.ActiveRevision); !errors.Is(err, ErrRevisionSecretsUnavailable) {
		t.Fatalf("staging accepted a disabled reference: %v", err)
	}
	if retry, err := s.StageOrgRollback(ctx, key, org.ID, app, "rollback", baseline.ActiveRevision); err != nil || retry.ID != rollback.ID {
		t.Fatalf("idempotent retry did not return the existing operation: %+v, %v", retry, err)
	}
	current, err := s.OrgApp(ctx, key, org.ID, app)
	if err != nil || current.ActiveRevision != next.RevisionID || current.DesiredRevision != rollback.RevisionID || len(current.SecretVersions) != 0 {
		t.Fatalf("refused rollback changed serving state: %+v, %v", current, err)
	}
}
