package appdir

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

func TestPgStagedDeploymentLimitAcrossApps(t *testing.T) {
	s := newOrgRolloutTestStore(t)
	ctx := t.Context()
	if err := s.Migrate(ctx, "../../../infra/migrations/0027_app_artifact_preparation.sql", "../../../infra/migrations/0103_artifact_preparation_attempts.sql", "../../../infra/migrations/0104_allocation_weight_progress.sql"); err != nil {
		t.Fatal(err)
	}
	owner, _, err := s.IssueLocalIdentity(ctx, "staging-owner", "staging-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, owner, "staging")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := appspec.Load("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	type release struct {
		spec   json.RawMessage
		digest string
	}
	makeRelease := func(app string, idleDelta int) release {
		t.Helper()
		appSpec := spec
		appSpec.Name = app
		appSpec.Session.IdleTimeoutS += idleDelta
		data, err := json.Marshal(appSpec)
		if err != nil {
			t.Fatal(err)
		}
		digest, err := appSpec.Digest()
		if err != nil {
			t.Fatal(err)
		}
		return release{data, digest}
	}
	for _, app := range []string{"echo", "other"} {
		r := makeRelease(app, 0)
		if _, err := s.DeployOrgApp(ctx, owner, org.ID, app, r.spec, r.digest, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.UpdateOrgFleetLimits(ctx, org.ID, FleetLimitsUpdate{MaxStagedDeployments: intp(1)}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateFleetLimits(ctx, org.ID, "echo", FleetLimitsUpdate{MaxAllocations: intp(2)}); err != nil {
		t.Fatal(err)
	}
	stage := func(app, key string, r release) (OrgDeployment, error) {
		return s.StageOrgDeployment(ctx, owner, org.ID, app, key, r.spec, r.digest, nil)
	}
	releases := map[string]release{"echo": makeRelease("echo", 1), "other": makeRelease("other", 1)}
	type outcome struct {
		app string
		op  OrgDeployment
		err error
	}
	start := make(chan struct{})
	results := make(chan outcome, 2)
	for app, rel := range releases {
		go func() {
			<-start
			op, err := stage(app, app, rel)
			results <- outcome{app, op, err}
		}()
	}
	close(start)
	success, refused := <-results, <-results
	if success.err != nil {
		success, refused = refused, success
	}
	if success.err != nil || !errors.Is(refused.err, ErrStagedDeploymentQuota) {
		t.Fatalf("staging at cap: %+v / %+v", success, refused)
	}
	if op, err := stage(success.app, success.app, releases[success.app]); err != nil || op.ID != success.op.ID {
		t.Fatalf("idempotent retry at cap: %+v %v", op, err)
	}
	replacement, err := stage(success.app, "replace", makeRelease(success.app, 2))
	if err != nil || replacement.ID == success.op.ID {
		t.Fatalf("replacement at cap: %+v %v", replacement, err)
	}
	if fleet, err := s.OrgFleet(ctx, org.ID); err != nil || fleet.Usage.StagedDeployments != 1 {
		t.Fatalf("operator view after replacement: %+v %v", fleet, err)
	}
	if _, err := s.CancelOrgDeployment(ctx, owner, org.ID, success.app, replacement.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := stage(refused.app, refused.app, releases[refused.app]); err != nil {
		t.Fatalf("cancellation should free a staging slot: %v", err)
	}
}
