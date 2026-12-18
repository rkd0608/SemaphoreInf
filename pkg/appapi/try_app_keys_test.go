package appapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Plan 26 J5 (user decision 2026-11-29): a developer may mint the 5-minute, single-app session
// key that `connect` and the console test page use, and revoke only their own.
func TestPgDevelopersMintAndRevokeOnlyShortTryAppKeys(t *testing.T) {
	store, dsn := pilotTestStoreWithDSN(t)
	const migrations = "../../infra/migrations/"
	if err := store.Migrate(t.Context(), migrations+"0010_app_organizations.sql", migrations+"0011_app_deployment_revisions.sql", migrations+"0074_org_app_delete.sql", migrations+"0075_service_key_creator.sql", migrations+"0076_org_registry_limit.sql", migrations+"0077_app_incarnations.sql", migrations+"0024_app_revision_image_identity.sql",
		migrations+"0012_local_rollout_workers.sql", migrations+"0030_app_replica_ingress.sql", migrations+"0056_session_reroute.sql", migrations+"0059_event_outbox.sql", migrations+"0060_console_reads.sql", migrations+"0061_event_stream.sql", migrations+"0062_app_log_batches.sql", migrations+"0064_session_measures.sql", migrations+"0025_local_startup_reports.sql", migrations+"0013_local_rollback.sql", migrations+"0014_local_traffic_controls.sql",
		migrations+"0017_app_session_grants.sql", migrations+"0108_realtime_grants.sql", migrations+"0023_app_session_duration_policy.sql", migrations+"0042_org_queue_limits.sql", migrations+"0019_app_organization_archive.sql", migrations+"0020_app_invitation_lifecycle.sql", migrations+"0021_app_service_key_rotation_audit.sql", migrations+"0022_app_service_key_permissions.sql"); err != nil {
		t.Fatal(err)
	}
	api, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalOrganizations(bytes.Repeat([]byte{17}, 32)); err != nil {
		t.Fatal(err)
	}
	handler := api.Handler()
	ctx := t.Context()
	send := func(method, path, credential string, body any, want int) map[string]any {
		t.Helper()
		data, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, bytes.NewReader(data)).WithContext(ctx)
		r.Header.Set("Authorization", "Bearer "+credential)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, r)
		if response.Code != want {
			t.Fatalf("%s %s: HTTP %d, want %d: %s", method, path, response.Code, want, response.Body.String())
		}
		var value envelope
		_ = json.Unmarshal(response.Body.Bytes(), &value)
		object, _ := value.Data.(map[string]any)
		return object
	}
	human := func(subject string) string {
		t.Helper()
		token, _, err := store.IssueLocalIdentity(ctx, subject, subject+"@example.test")
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	owner, developer, otherDeveloper, viewer := human("try-owner"), human("try-dev"), human("try-dev-2"), human("try-viewer")
	org, err := store.CreateOrganization(ctx, owner, "try")
	if err != nil {
		t.Fatal(err)
	}
	root := "/v1/orgs/" + org.ID
	for subject, role := range map[string]string{"try-dev": "developer", "try-dev-2": "developer", "try-viewer": "viewer"} {
		token := map[string]string{"try-dev": developer, "try-dev-2": otherDeveloper, "try-viewer": viewer}[subject]
		invite := send(http.MethodPost, root+"/invitations", owner, map[string]string{"email": subject + "@example.test", "role": role}, http.StatusCreated)
		send(http.MethodPost, root+"/invitations/redeem", token, map[string]any{"token": invite["token"]}, http.StatusOK)
	}
	var spec map[string]any
	if err := json.Unmarshal(echoSpec(t), &spec); err != nil {
		t.Fatal(err)
	}
	spec["name"] = "echo"
	send(http.MethodPut, root+"/apps/echo", owner, map[string]any{"spec": spec}, http.StatusOK)

	tryKey := func(token string, ttl, want int) map[string]any {
		t.Helper()
		return send(http.MethodPost, root+"/keys", token,
			map[string]any{"name": "sema-app-connect", "app": "echo", "scopes": []string{"sessions:mint"}, "ttl_seconds": ttl}, want)
	}
	mine := tryKey(developer, 300, http.StatusCreated)
	tryKey(developer, 301, http.StatusForbidden) // longer than a try key: owners and admins only
	tryKey(viewer, 300, http.StatusForbidden)
	send(http.MethodPost, root+"/keys", developer, map[string]any{"name": "reader", "scopes": []string{"apps:read"}, "ttl_seconds": 300}, http.StatusForbidden)

	// The developer's key mints a one-use grant like any session key.
	if grant := send(http.MethodPost, root+"/apps/echo/session-grants", mine["token"].(string), map[string]int{"max_duration_s": 0}, http.StatusCreated); grant["token"] == "" {
		t.Fatalf("grant: %v", grant)
	}
	expiring := tryKey(developer, 300, http.StatusCreated)
	send(http.MethodPost, root+"/apps/echo/session-grants", expiring["token"].(string), map[string]int{"max_duration_s": 0}, http.StatusCreated)
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(ctx) }()
	if _, err := db.Exec(ctx, `UPDATE app_org_service_keys SET expires_at=clock_timestamp()-interval '1 second' WHERE key_id=$1`,
		expiring["id"]); err != nil {
		t.Fatal(err)
	}
	send(http.MethodPost, root+"/apps/echo/session-grants", expiring["token"].(string), map[string]int{"max_duration_s": 0}, http.StatusUnauthorized)
	ownerKey := tryKey(owner, 3600, http.StatusCreated)
	send(http.MethodDelete, root+"/keys/"+ownerKey["id"].(string), developer, nil, http.StatusForbidden)
	send(http.MethodDelete, root+"/keys/"+mine["id"].(string), otherDeveloper, nil, http.StatusForbidden)
	send(http.MethodDelete, root+"/keys/"+mine["id"].(string), developer, nil, http.StatusOK)
	send(http.MethodPost, root+"/apps/echo/session-grants", mine["token"].(string), map[string]int{"max_duration_s": 0}, http.StatusUnauthorized)
	send(http.MethodDelete, root+"/keys/"+ownerKey["id"].(string), owner, nil, http.StatusOK)

	// While the organization archives, no new try key, but a developer can still revoke theirs.
	late := tryKey(developer, 300, http.StatusCreated)
	if _, err := store.ArchiveOrganization(ctx, owner, org.ID); err != nil {
		t.Fatal(err)
	}
	tryKey(developer, 300, http.StatusConflict)
	send(http.MethodDelete, root+"/keys/"+late["id"].(string), developer, nil, http.StatusOK)
}
