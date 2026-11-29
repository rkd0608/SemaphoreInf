package appapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

func TestPgStageDeploymentAndRetainServingRevision(t *testing.T) {
	store := pilotTestStore(t)
	if err := store.Migrate(t.Context(), "../../infra/migrations/0010_app_organizations.sql", "../../infra/migrations/0019_app_organization_archive.sql", "../../infra/migrations/0021_app_service_key_rotation_audit.sql", "../../infra/migrations/0022_app_service_key_permissions.sql"); err != nil {
		t.Fatal(err)
	}
	identity := func(subject string) (string, string) {
		t.Helper()
		token, _, err := store.IssueLocalIdentity(t.Context(), subject, subject+"@example.test")
		if err != nil {
			t.Fatal(err)
		}
		org, err := store.CreateOrganization(t.Context(), token, subject)
		if err != nil {
			t.Fatal(err)
		}
		return token, org.ID
	}
	owner, org := identity("stage-owner")
	other, _ := identity("stage-other")
	raw := echoSpec(t)
	spec, err := appspec.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	// Seed a serving row in the Gate A schema and backfill it twice.
	if _, err := store.Deploy(t.Context(), org, spec.Name, raw, digest, nil); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := store.Migrate(t.Context(), "../../infra/migrations/0011_app_deployment_revisions.sql", "../../infra/migrations/0074_org_app_delete.sql", "../../infra/migrations/0075_service_key_creator.sql", "../../infra/migrations/0076_org_registry_limit.sql", "../../infra/migrations/0077_app_incarnations.sql", "../../infra/migrations/0024_app_revision_image_identity.sql"); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Migrate(t.Context(), "../../infra/migrations/0012_local_rollout_workers.sql", "../../infra/migrations/0030_app_replica_ingress.sql", "../../infra/migrations/0056_session_reroute.sql", "../../infra/migrations/0059_event_outbox.sql", "../../infra/migrations/0060_console_reads.sql", "../../infra/migrations/0061_event_stream.sql", "../../infra/migrations/0062_app_log_batches.sql", "../../infra/migrations/0064_session_measures.sql", "../../infra/migrations/0025_local_startup_reports.sql", "../../infra/migrations/0013_local_rollback.sql",
		"../../infra/migrations/0014_local_traffic_controls.sql"); err != nil {
		t.Fatal(err)
	}
	handler := func() http.Handler {
		t.Helper()
		s, err := New(store, admin, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.EnableLocalOrganizations(bytes.Repeat([]byte{17}, 32)); err != nil {
			t.Fatal(err)
		}
		return s.Handler()
	}
	h := handler()
	root := "/v1/orgs/" + org + "/apps/echo"
	get := func(path, token string, want int) any {
		t.Helper()
		code, env, body := call(t, h, http.MethodGet, path, token, nil)
		if code != want {
			t.Fatalf("GET %s returned %d, want %d: %s", path, code, want, body)
		}
		return env.Data
	}
	checkApp := func(active, desired string) {
		t.Helper()
		app := get(root, owner, http.StatusOK).(map[string]any)
		if app["active_revision_id"] != active || app["desired_revision_id"] != desired || app["spec_sha256"] != digest {
			t.Fatalf("unexpected active/desired state: %v", app)
		}
	}
	app := get(root, owner, http.StatusOK).(map[string]any)
	active := app["active_revision_id"].(string)
	checkApp(active, active)

	candidate := func(bump int) map[string]any {
		next := spec
		next.Health.StartupTimeoutS += bump
		return map[string]any{"spec": next}
	}
	stage := func(key, token string, bump, want int) map[string]any {
		t.Helper()
		encoded, err := json.Marshal(candidate(bump))
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, root+"/deployments", bytes.NewReader(encoded))
		req.Header.Set("Authorization", "Bearer "+token)
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("stage returned %d, want %d: %s", w.Code, want, w.Body)
		}
		if want != http.StatusAccepted {
			return nil
		}
		var env envelope
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		op := env.Data.(map[string]any)
		if w.Header().Get("Location") != root+"/deployments/"+op["id"].(string) {
			t.Fatal("missing operation Location")
		}
		return op
	}
	stage("", owner, 1, http.StatusBadRequest)
	stage("first", other, 1, http.StatusNotFound)
	first := stage("first", owner, 1, http.StatusAccepted)
	firstID, firstRev := first["id"].(string), first["revision_id"].(string)
	checkApp(active, firstRev)
	if code, _, body := call(t, h, http.MethodPost, root+"/deployments/"+firstID+"/promote", owner, nil); code != http.StatusConflict {
		t.Fatalf("unready candidate promotion returned %d: %s", code, body)
	}
	if code, _, _ := call(t, h, http.MethodPut, root, owner, candidate(2)); code != http.StatusConflict {
		t.Fatalf("scoped PUT replaced a serving revision: %d", code)
	}
	h = handler()
	if retry := stage("first", owner, 1, http.StatusAccepted); retry["id"] != firstID {
		t.Fatal("retry created a new operation")
	}
	stage("first", owner, 2, http.StatusConflict)
	second := stage("second", owner, 2, http.StatusAccepted)
	secondID, secondRev := second["id"].(string), second["revision_id"].(string)
	checkApp(active, secondRev)
	firstPath := root + "/deployments/" + firstID
	if first := get(firstPath, owner, http.StatusOK).(map[string]any); first["state"] != "superseded" {
		t.Fatalf("previous operation remained actionable: %v", first)
	}
	get(firstPath, other, http.StatusNotFound)
	if code, _, _ := call(t, h, http.MethodPost, firstPath+"/cancel", owner, nil); code != http.StatusConflict {
		t.Fatalf("superseded cancellation returned %d", code)
	}
	for range 2 {
		code, env, body := call(t, h, http.MethodPost, root+"/deployments/"+secondID+"/cancel", owner, nil)
		if code != http.StatusOK || env.Data.(map[string]any)["state"] != "cancelled" {
			t.Fatalf("cancel returned %d: %s", code, body)
		}
	}
	checkApp(active, active)
	if history := get(root+"/deployments", owner, http.StatusOK).([]any); len(history) != 2 {
		t.Fatalf("unexpected deployment history: %v", history)
	}
	revision := get(root+"/revisions/"+firstRev, owner, http.StatusOK).(map[string]any)
	if revision["spec_sha256"] == digest || revision["spec"] != nil {
		t.Fatalf("wrong candidate metadata: %v", revision)
	}
	rec, err := store.App(t.Context(), "echo")
	if err != nil || rec.SpecSHA256 != digest || rec.Version != 1 {
		t.Fatalf("staging changed serving registry: %+v %v", rec, err)
	}
}
