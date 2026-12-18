package appapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/realtime"
)

// playgroundResolver resolves every catalog ref to the org's own echo app.
type playgroundResolver struct{ owner string }

func (p playgroundResolver) Resolve(_ context.Context, ref realtime.ModelRef, caller realtime.Caller) (realtime.Resolution, error) {
	if caller.Purpose != realtime.PurposePlayground {
		return realtime.Resolution{}, realtime.ErrPlaygroundOnly
	}
	if ref.Raw == "missing/model" {
		return realtime.Resolution{}, realtime.ErrModelNotFound
	}
	return realtime.Resolution{Ref: ref, ResolvedModel: ref.Raw + "@2026-12-17", Revision: "2026-12-17", OwnerOrgID: p.owner, App: "echo",
		Metered: true, PriceMicrosPerMinute: 1, AdapterVersion: "2026-12-17"}, nil
}

// The console mints playground secrets for signed-in developers, and service keys can carry
// the standalone realtime scopes (Plan 39 §9a).
func TestPgRealtimePlaygroundSecretsAndRealtimeKeys(t *testing.T) {
	store, _ := pilotTestStoreWithDSN(t)
	const migrations = "../../infra/migrations/"
	if err := store.Migrate(t.Context(), migrations+"0010_app_organizations.sql", migrations+"0011_app_deployment_revisions.sql", migrations+"0074_org_app_delete.sql", migrations+"0075_service_key_creator.sql", migrations+"0076_org_registry_limit.sql", migrations+"0077_app_incarnations.sql", migrations+"0024_app_revision_image_identity.sql",
		migrations+"0012_local_rollout_workers.sql", migrations+"0030_app_replica_ingress.sql", migrations+"0056_session_reroute.sql", migrations+"0059_event_outbox.sql", migrations+"0060_console_reads.sql", migrations+"0061_event_stream.sql", migrations+"0062_app_log_batches.sql", migrations+"0064_session_measures.sql", migrations+"0025_local_startup_reports.sql", migrations+"0013_local_rollback.sql", migrations+"0014_local_traffic_controls.sql",
		migrations+"0017_app_session_grants.sql", migrations+"0108_realtime_grants.sql", migrations+"0023_app_session_duration_policy.sql", migrations+"0042_org_queue_limits.sql", migrations+"0019_app_organization_archive.sql", migrations+"0020_app_invitation_lifecycle.sql", migrations+"0021_app_service_key_rotation_audit.sql", migrations+"0022_app_service_key_permissions.sql",
		// 0108 again, last, as on boot: its key-scope check must be the one in force.
		migrations+"0108_realtime_grants.sql"); err != nil {
		t.Fatal(err)
	}
	api, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalOrganizations(bytes.Repeat([]byte{17}, 32)); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	owner, _, err := store.IssueLocalIdentity(ctx, "pg-owner", "pg-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "playground")
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableRealtimePlayground(RealtimePlayground{Resolver: playgroundResolver{owner: org.ID}}); err != nil {
		t.Fatal(err)
	}
	handler := api.Handler()
	send := func(method, path, credential string, body any, want int) []byte {
		t.Helper()
		data, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, bytes.NewReader(data)).WithContext(ctx)
		r.Header.Set("Authorization", "Bearer "+credential)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, r)
		if response.Code != want {
			t.Fatalf("%s %s: HTTP %d, want %d: %s", method, path, response.Code, want, response.Body.String())
		}
		return response.Body.Bytes()
	}
	root := "/v1/orgs/" + org.ID
	var spec map[string]any
	if err := json.Unmarshal(echoSpec(t), &spec); err != nil {
		t.Fatal(err)
	}
	spec["name"] = "echo"
	send(http.MethodPut, root+"/apps/echo", owner, map[string]any{"spec": spec}, http.StatusOK)

	body := send(http.MethodPost, root+"/realtime/playground_secrets", owner,
		map[string]any{"session": map[string]any{"model": "semafore/fake-turn", "instructions": "hello"}}, http.StatusCreated)
	var got struct {
		Data playgroundSecretResponse `json:"data"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got.Data.Value, "sg_") || got.Data.XSemafore.MaxSessionSeconds != 300 || got.Data.XSemafore.IdleTimeoutSeconds != 60 {
		t.Fatalf("secret %+v", got.Data)
	}
	terms, err := store.RealtimeGrantTerms(ctx, got.Data.Value)
	if err != nil || terms.Purpose != realtime.PurposePlayground || string(terms.Preset) != `{"instructions": "hello"}` {
		t.Fatalf("terms %+v %v", terms, err)
	}
	send(http.MethodPost, root+"/realtime/playground_secrets", owner, map[string]any{"session": map[string]any{"model": "missing/model"}}, http.StatusNotFound)
	// Unauthenticated: refused before the model is resolved, so nothing about it leaks.
	send(http.MethodPost, root+"/realtime/playground_secrets", "usr_nobody", map[string]any{"session": map[string]any{"model": "missing/model"}}, http.StatusUnauthorized)
	send(http.MethodPost, root+"/realtime/playground_secrets", owner, map[string]any{"session": map[string]any{}}, http.StatusBadRequest)

	for _, scope := range []string{"realtime:mint", "realtime:test"} {
		key := send(http.MethodPost, root+"/keys", owner, map[string]any{"name": scope, "scopes": []string{scope}}, http.StatusCreated)
		wantPrefix := map[string]string{"realtime:mint": `"svc_`, "realtime:test": `"svc_test_`}[scope]
		if !bytes.Contains(key, []byte(`"token":`+wantPrefix)) {
			t.Fatalf("%s key %s", scope, key)
		}
		send(http.MethodPost, root+"/keys", owner, map[string]any{"name": "x", "scopes": []string{scope, "apps:read"}}, http.StatusBadRequest)
	}
	mint := send(http.MethodPost, root+"/keys", owner, map[string]any{"name": "svc", "scopes": []string{"models:invoke"}}, http.StatusCreated)
	var key struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(mint, &key)
	send(http.MethodPost, root+"/realtime/playground_secrets", key.Data.Token, map[string]any{"session": map[string]any{"model": "semafore/fake-turn"}}, http.StatusForbidden)
}
