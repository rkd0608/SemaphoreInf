package appapi

import (
	"bytes"
	"net/http"
	"testing"
)

func TestPgOperatorSetsAndReadsOrgFleetLimits(t *testing.T) {
	store := pilotTestStore(t)
	const migrations = "../../infra/migrations/"
	if err := store.Migrate(t.Context(), migrations+"0010_app_organizations.sql", migrations+"0018_app_hosted_identity.sql",
		migrations+"0019_app_organization_archive.sql", migrations+"0020_app_invitation_lifecycle.sql",
		migrations+"0021_app_service_key_rotation_audit.sql", migrations+"0022_app_service_key_permissions.sql",
		migrations+"0011_app_deployment_revisions.sql", migrations+"0074_org_app_delete.sql", migrations+"0075_service_key_creator.sql", migrations+"0076_org_registry_limit.sql", migrations+"0077_app_incarnations.sql", migrations+"0012_local_rollout_workers.sql",
		migrations+"0013_local_rollback.sql", migrations+"0014_local_traffic_controls.sql", migrations+"0017_app_session_grants.sql", migrations+"0108_realtime_grants.sql",
		migrations+"0024_app_revision_image_identity.sql", migrations+"0027_app_artifact_preparation.sql", migrations+"0103_artifact_preparation_attempts.sql", migrations+"0104_allocation_weight_progress.sql"); err != nil {
		t.Fatal(err)
	}
	s, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnableLocalOrganizations(bytes.Repeat([]byte{17}, 32)); err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	request := func(method, path, token string, body any, want int) map[string]any {
		t.Helper()
		code, env, raw := call(t, h, method, path, token, body)
		if code != want {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, code, want, raw)
		}
		data, _ := env.Data.(map[string]any)
		return data
	}
	owner := request(http.MethodPost, "/v1/operator/local-identities", admin,
		map[string]string{"subject": "owner", "email": "owner@example.test"}, http.StatusCreated)["token"].(string)
	org := request(http.MethodPost, "/v1/orgs", owner, map[string]string{"name": "Fleet team"}, http.StatusCreated)["id"].(string)
	path := "/v1/operator/orgs/" + org + "/fleet-limits"

	// Only the operator may read or change fleet limits; an organization owner may not.
	request(http.MethodPut, path, owner, map[string]any{"max_allocations": 2}, http.StatusUnauthorized)
	request(http.MethodGet, path, owner, nil, http.StatusUnauthorized)
	for _, invalid := range []map[string]any{{}, {"max_gpus": -1}, {"max_hourly_cost_micros": -5}, {"max_staged_deployments": -1}, {"max_allocations": 1, "unknown": 1}} {
		request(http.MethodPut, path, admin, invalid, http.StatusBadRequest)
	}
	request(http.MethodPut, "/v1/operator/orgs/org_missing/fleet-limits", admin, map[string]any{"max_gpus": 1}, http.StatusNotFound)

	set := request(http.MethodPut, path, admin, map[string]any{"max_allocations": 2, "max_hourly_cost_micros": 5_000_000}, http.StatusOK)
	limits := set["limits"].(map[string]any)
	if limits["max_allocations"] != float64(2) || limits["max_hourly_cost_micros"] != float64(5_000_000) || limits["max_gpus"] != float64(0) {
		t.Fatalf("limits after set: %v", set)
	}
	// Only supplied fields change.
	request(http.MethodPut, path, admin, map[string]any{"max_gpus": 4, "max_staged_deployments": 1}, http.StatusOK)
	request(http.MethodPut, path, admin, map[string]any{"max_gpus_by_type": map[string]any{"H100": nil}}, http.StatusBadRequest)
	request(http.MethodPut, path, admin, map[string]any{"max_gpus_by_type": map[string]int{"H100": 1, "L40S": 2}}, http.StatusOK)
	request(http.MethodPut, path, admin, map[string]any{"max_gpus_by_type": map[string]int{"H100": 0}}, http.StatusOK)
	read := request(http.MethodGet, path, admin, nil, http.StatusOK)
	limits, usage := read["limits"].(map[string]any), read["usage"].(map[string]any)
	byType := limits["max_gpus_by_type"].(map[string]any)
	if limits["max_allocations"] != float64(2) || limits["max_gpus"] != float64(4) ||
		limits["max_staged_deployments"] != float64(1) || usage["staged_deployments"] != float64(0) ||
		usage["allocations"] != float64(0) || len(byType) != 1 || byType["L40S"] != float64(2) {
		t.Fatalf("limits after partial update: %v", read)
	}
	request(http.MethodPut, path, admin, map[string]any{"max_allocations": 0, "max_gpus": 0, "max_hourly_cost_micros": 0, "max_staged_deployments": 0}, http.StatusOK)
	if read := request(http.MethodGet, path, admin, nil, http.StatusOK); read["limits"].(map[string]any)["max_allocations"] != float64(0) {
		t.Fatalf("limits were not cleared: %v", read)
	}

	request(http.MethodPut, "/v1/orgs/"+org+"/apps/echo", owner, map[string]any{"spec": echoSpec(t)}, http.StatusOK)
	other := request(http.MethodPost, "/v1/orgs", owner, map[string]string{"name": "Other team"}, http.StatusCreated)["id"].(string)
	appPath := "/v1/operator/orgs/" + org + "/apps/echo/fleet-limits"
	request(http.MethodGet, appPath, owner, nil, http.StatusUnauthorized)
	request(http.MethodPut, appPath, owner, map[string]int{"max_creates_per_minute": 1}, http.StatusUnauthorized)
	request(http.MethodGet, "/v1/operator/orgs/"+other+"/apps/echo/fleet-limits", admin, nil, http.StatusNotFound)
	request(http.MethodPut, "/v1/operator/orgs/"+other+"/apps/echo/fleet-limits", admin, map[string]int{"max_gpus": 1}, http.StatusNotFound)
	request(http.MethodPut, appPath, admin, map[string]int{"max_staged_deployments": 1}, http.StatusBadRequest)

	scoped := request(http.MethodPut, appPath, admin, map[string]any{
		"max_creates_per_minute": 1,
		"max_gpus_by_type":       map[string]int{"H100": 1},
	}, http.StatusOK)["limits"].(map[string]any)
	if scoped["max_creates_per_minute"] != float64(1) || scoped["max_gpus_by_type"].(map[string]any)["H100"] != float64(1) {
		t.Fatalf("unexpected app policy: %v", scoped)
	}
	request(http.MethodPut, appPath, admin, map[string]int{"max_creates_per_minute": 0}, http.StatusOK)
	scoped = request(http.MethodGet, appPath, admin, nil, http.StatusOK)["limits"].(map[string]any)
	orgLimits := request(http.MethodGet, path, admin, nil, http.StatusOK)["limits"].(map[string]any)
	if scoped["max_creates_per_minute"] != float64(0) || scoped["max_gpus_by_type"].(map[string]any)["H100"] != float64(1) ||
		orgLimits["max_gpus_by_type"].(map[string]any)["L40S"] != float64(2) {
		t.Fatalf("a patch affected another field or scope: app=%v org=%v", scoped, orgLimits)
	}
}
