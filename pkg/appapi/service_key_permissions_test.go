package appapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5" //nolint:depguard // test fixture opens a private schema

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func TestPgOrganizationServiceKeyPermissions(t *testing.T) {
	ctx := t.Context()
	store, dsn := pilotTestStoreWithDSN(t)
	const migrations = "../../infra/migrations/"
	if err := store.Migrate(ctx, migrations+"0010_app_organizations.sql", migrations+"0011_app_deployment_revisions.sql", migrations+"0074_org_app_delete.sql", migrations+"0075_service_key_creator.sql", migrations+"0076_org_registry_limit.sql", migrations+"0077_app_incarnations.sql", migrations+"0024_app_revision_image_identity.sql",
		migrations+"0012_local_rollout_workers.sql", migrations+"0030_app_replica_ingress.sql", migrations+"0056_session_reroute.sql", migrations+"0059_event_outbox.sql", migrations+"0060_console_reads.sql", migrations+"0061_event_stream.sql", migrations+"0062_app_log_batches.sql", migrations+"0064_session_measures.sql", migrations+"0025_local_startup_reports.sql", migrations+"0013_local_rollback.sql", migrations+"0014_local_traffic_controls.sql",
		migrations+"0017_app_session_grants.sql", migrations+"0019_app_organization_archive.sql", migrations+"0021_app_service_key_rotation_audit.sql",
		migrations+"0039_app_output_opt_in.sql"); err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.IssueLocalIdentity(ctx, "scope-owner", "scope-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "Scope team")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := store.CreateOrganization(ctx, owner, "Other team")
	if err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(ctx) }()
	legacyID, legacyToken := "key_"+strings.Repeat("a", 64), "svc_"+strings.Repeat("b", 64)
	if _, err := db.Exec(ctx, `
INSERT INTO app_org_service_keys (key_id,org_id,token_hash,name,scopes,expires_at)
VALUES ($1,$2,$3,'original status reader',ARRAY['apps:read'],clock_timestamp()+interval '1 hour')`,
		legacyID, org.ID, fmt.Sprintf("%x", sha256.Sum256([]byte(legacyToken)))); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx, migrations+"0022_app_service_key_permissions.sql"); err != nil {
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
	root := "/v1/orgs/" + org.ID
	request := func(method, path, token string, body any, want int) (any, string) {
		t.Helper()
		code, response, raw := call(t, handler, method, path, token, body)
		if code != want {
			t.Fatalf("%s %s: HTTP %d, want %d: %s", method, path, code, want, raw)
		}
		return response.Data, raw
	}
	agent, err := store.Join(ctx, appdir.KindAgent, "scope-agent", "local", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	gateway, err := appdir.NewGateway(ctx, appdir.GatewayConfig{Store: store, ID: "scope-gateway", TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	for _, app := range []string{"alpha", "beta"} {
		var spec map[string]any
		if err := json.Unmarshal(echoSpec(t), &spec); err != nil {
			t.Fatal(err)
		}
		spec["name"] = app
		request(http.MethodPut, root+"/apps/"+app, owner, map[string]any{"spec": spec}, http.StatusOK)
		// App output is opt-in (ADR-067): the owner keeps it for a day.
		if data, _ := request(http.MethodPut, root+"/apps/"+app+"/app-output", owner, map[string]int{"retention_hours": 24}, http.StatusOK); data.(map[string]any)["retention_hours"] != float64(24) {
			t.Fatalf("%s output opt-in: %v", app, data)
		}
		dir := appdir.LocalRolloutDirectory{Store: store, App: app}
		_, replica, ok, err := dir.ClaimSlot(ctx, agent, appdir.SlotClaim{ReplicaID: app + "-worker", Host: "127.0.0.1", Port: 9876})
		if err != nil || !ok {
			t.Fatalf("claim %s: %t %v", app, ok, err)
		}
		if err := dir.Transition(ctx, agent, replica.ID, appdir.StateStarting, appdir.StateReady); err != nil {
			t.Fatal(err)
		}
		if err := store.PutLogs(ctx, agent, replica.ID, app+"-scope-log"); err != nil {
			t.Fatal(err)
		}
		lease, err := gateway.Acquire(ctx, org.ID, app)
		if err != nil {
			t.Fatal(err)
		}
		if err := gateway.Connected(ctx, lease); err != nil {
			t.Fatal(err)
		}
		if err := gateway.Release(ctx, lease, "fixture", false); err != nil {
			t.Fatal(err)
		}
	}
	issue := func(app, scope string, want int) map[string]any {
		t.Helper()
		data, _ := request(http.MethodPost, root+"/keys", owner, map[string]any{"app": app, "name": scope, "scopes": []string{scope}}, want)
		if data == nil {
			return nil
		}
		return data.(map[string]any)
	}
	usage := issue("alpha", "usage:read", http.StatusCreated)
	logs := issue("alpha", "logs:read", http.StatusCreated)
	status := issue("", "apps:read", http.StatusCreated)
	deploy := issue("", "deploy:write", http.StatusCreated)
	issue("alpha", "deploy:write", http.StatusBadRequest)
	issue("missing", "logs:read", http.StatusNotFound)
	issue("", "org:archive", http.StatusBadRequest)
	usageToken, logToken := usage["token"].(string), logs["token"].(string)
	statusToken := status["token"].(string)
	if err := store.Migrate(ctx, migrations+"0017_app_session_grants.sql", migrations+"0022_app_service_key_permissions.sql"); err != nil {
		t.Fatal(err)
	}

	request(http.MethodGet, root+"/apps", statusToken, nil, http.StatusOK)
	request(http.MethodGet, root+"/apps/alpha/logs", statusToken, nil, http.StatusForbidden)
	request(http.MethodGet, root+"/usage", statusToken, nil, http.StatusForbidden)
	request(http.MethodGet, root+"/apps/alpha/logs", usageToken, nil, http.StatusForbidden)
	request(http.MethodGet, root+"/apps/beta/logs", logToken, nil, http.StatusNotFound)
	request(http.MethodGet, root+"/usage", logToken, nil, http.StatusForbidden)
	request(http.MethodGet, root+"/apps", usageToken, nil, http.StatusForbidden)
	request(http.MethodGet, "/v1/orgs/"+foreign.ID+"/usage", usageToken, nil, http.StatusNotFound)
	request(http.MethodPost, root+"/archive", deploy["token"].(string), nil, http.StatusForbidden)

	keyMetadata := func(id any) map[string]any {
		t.Helper()
		data, _ := request(http.MethodGet, root+"/keys", owner, nil, http.StatusOK)
		for _, item := range data.([]any) {
			key := item.(map[string]any)
			if key["id"] == id {
				return key
			}
		}
		t.Fatalf("missing key %v", id)
		return nil
	}
	if keyMetadata(usage["id"])["last_used_at"] != nil || keyMetadata(logs["id"])["last_used_at"] != nil {
		t.Fatal("refused requests counted as key use")
	}
	if _, raw := request(http.MethodGet, root+"/apps/alpha/logs", logToken, nil, http.StatusOK); !strings.Contains(raw, "alpha-scope-log") {
		t.Fatal("scoped log read did not return its app's logs")
	}
	// A logs:read key reads the output setting but cannot change it; values are bounded.
	if data, _ := request(http.MethodGet, root+"/apps/alpha/app-output", logToken, nil, http.StatusOK); data.(map[string]any)["retention_hours"] != float64(24) {
		t.Fatalf("output setting: %v", data)
	}
	request(http.MethodPut, root+"/apps/alpha/app-output", logToken, map[string]int{"retention_hours": 0}, http.StatusForbidden)
	request(http.MethodPut, root+"/apps/alpha/app-output", owner, map[string]int{"retention_hours": 721}, http.StatusBadRequest)
	request(http.MethodPut, root+"/apps/alpha/app-output", owner, map[string]any{}, http.StatusBadRequest)
	data, _ := request(http.MethodGet, root+"/usage", usageToken, nil, http.StatusOK)
	apps := data.(map[string]any)["apps"].([]any)
	if len(apps) != 1 || apps[0].(map[string]any)["app"] != "alpha" || apps[0].(map[string]any)["sessions"] != float64(1) {
		t.Fatal("app-bound usage totals included another app or missed the settled session")
	}
	request(http.MethodGet, root+"/usage?app=beta", usageToken, nil, http.StatusNotFound)
	now := time.Now().UTC().Truncate(time.Second)
	window := url.Values{"from": {now.Add(-time.Minute).Format(time.RFC3339)}, "to": {now.Add(time.Minute).Format(time.RFC3339)}}
	for _, path := range []string{"/usage/report?", "/usage/report.csv?"} {
		if _, raw := request(http.MethodGet, root+path+window.Encode(), usageToken, nil, http.StatusOK); !strings.Contains(raw, "alpha") || strings.Contains(raw, "beta") {
			t.Fatalf("app scope failed for %s", path)
		}
		request(http.MethodGet, root+path+window.Encode()+"&app=beta", usageToken, nil, http.StatusNotFound)
	}
	firstUse := keyMetadata(usage["id"])["last_used_at"]
	if firstUse == nil {
		t.Fatal("successful requests did not record key use")
	}
	firstAt, err := time.Parse(time.RFC3339Nano, firstUse.(string))
	if err != nil {
		t.Fatal(err)
	}
	request(http.MethodGet, root+"/usage", usageToken, nil, http.StatusOK)
	if keyMetadata(usage["id"])["last_used_at"] != firstUse {
		t.Fatal("usage timestamp was rewritten inside the sampling interval")
	}
	if _, err := db.Exec(ctx, `UPDATE app_org_service_keys SET last_used_at=clock_timestamp()-interval '2 minutes' WHERE key_id=$1`, usage["id"]); err != nil {
		t.Fatal(err)
	}
	request(http.MethodGet, root+"/usage", usageToken, nil, http.StatusOK)
	last := keyMetadata(usage["id"])["last_used_at"].(string)
	if latestAt, err := time.Parse(time.RFC3339Nano, last); err != nil || !latestAt.After(firstAt) {
		t.Fatalf("usage timestamp did not advance: %s, %v", last, err)
	}
	data, _ = request(http.MethodPost, root+"/keys/"+usage["id"].(string)+"/rotate", owner, map[string]int{}, http.StatusCreated)
	rotated := data.(map[string]any)
	request(http.MethodGet, root+"/usage?app=beta", rotated["token"].(string), nil, http.StatusNotFound)
	request(http.MethodGet, root+"/usage?app=alpha", rotated["token"].(string), nil, http.StatusOK)

	if keyMetadata(legacyID)["legacy_read_access"] != true || keyMetadata(status["id"])["legacy_read_access"] != nil {
		t.Fatal("migration replay granted legacy read access to a new key")
	}
	request(http.MethodGet, root+"/usage?app=beta", legacyToken, nil, http.StatusOK)
	request(http.MethodGet, root+"/apps/beta/logs", legacyToken, nil, http.StatusOK)
	data, _ = request(http.MethodPost, root+"/keys/"+legacyID+"/rotate", owner, map[string]int{}, http.StatusCreated)
	legacySuccessor := data.(map[string]any)["token"].(string)
	request(http.MethodGet, root+"/apps/beta/logs", legacySuccessor, nil, http.StatusOK)
}
