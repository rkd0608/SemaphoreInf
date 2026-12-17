package appapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5" //nolint:depguard // test fixture opens a private schema

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func TestPgOrganizationServiceKeyRotation(t *testing.T) {
	store, dsn := pilotTestStoreWithDSN(t)
	const migrations = "../../infra/migrations/"
	if err := store.Migrate(t.Context(), migrations+"0010_app_organizations.sql", migrations+"0011_app_deployment_revisions.sql", migrations+"0074_org_app_delete.sql", migrations+"0075_service_key_creator.sql", migrations+"0076_org_registry_limit.sql", migrations+"0077_app_incarnations.sql", migrations+"0024_app_revision_image_identity.sql",
		migrations+"0012_local_rollout_workers.sql", migrations+"0030_app_replica_ingress.sql", migrations+"0056_session_reroute.sql", migrations+"0059_event_outbox.sql", migrations+"0060_console_reads.sql", migrations+"0061_event_stream.sql", migrations+"0062_app_log_batches.sql", migrations+"0064_session_measures.sql", migrations+"0025_local_startup_reports.sql", migrations+"0013_local_rollback.sql", migrations+"0014_local_traffic_controls.sql",
		migrations+"0017_app_session_grants.sql", migrations+"0108_realtime_grants.sql", migrations+"0023_app_session_duration_policy.sql", migrations+"0042_org_queue_limits.sql", migrations+"0019_app_organization_archive.sql", migrations+"0021_app_service_key_rotation_audit.sql", migrations+"0022_app_service_key_permissions.sql"); err != nil {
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
	identity := func(subject string) (string, string) {
		t.Helper()
		token, _, err := store.IssueLocalIdentity(ctx, subject, subject+"@example.test")
		if err != nil {
			t.Fatal(err)
		}
		org, err := store.CreateOrganization(ctx, token, subject)
		if err != nil {
			t.Fatal(err)
		}
		return token, org.ID
	}
	owner, org := identity("rotation-owner")
	other, foreign := identity("rotation-other")
	root := "/v1/orgs/" + org
	const callerID = "fixture-client-request-id"
	send := func(method, path, credential string, body any) *httptest.ResponseRecorder {
		data, err := json.Marshal(body)
		if err != nil {
			panic(err) // Test payloads contain only JSON values.
		}
		r := httptest.NewRequest(method, path, bytes.NewReader(data)).WithContext(ctx)
		r.Header.Set("Authorization", "Bearer "+credential)
		r.Header.Set("X-Request-ID", callerID)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, r)
		return response
	}
	expect := func(response *httptest.ResponseRecorder, want int) envelope {
		t.Helper()
		if response.Code != want {
			t.Fatalf("HTTP %d, want %d: %s", response.Code, want, response.Body.String())
		}
		if id := response.Header().Get("X-Request-ID"); !strings.HasPrefix(id, "req_") || id == callerID {
			t.Fatalf("invalid response request ID: %q", id)
		}
		var value envelope
		if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	for _, name := range []string{"echo", "second-echo"} {
		var spec map[string]any
		if err := json.Unmarshal(echoSpec(t), &spec); err != nil {
			t.Fatal(err)
		}
		spec["name"] = name
		expect(send(http.MethodPut, root+"/apps/"+name, owner, map[string]any{"spec": spec}), http.StatusOK)
	}
	key := expect(send(http.MethodPost, root+"/keys", owner,
		map[string]any{"name": "session backend", "app": "echo", "scopes": []string{"sessions:mint"}, "ttl_seconds": 3600}), http.StatusCreated).Data.(map[string]any)
	oldID, oldToken := key["id"].(string), key["token"].(string)
	rotate := root + "/keys/" + oldID + "/rotate"
	grantPath := root + "/apps/echo/session-grants"
	mint := func(token string) string {
		t.Helper()
		return expect(send(http.MethodPost, grantPath, token, map[string]any{}), http.StatusCreated).Data.(map[string]any)["token"].(string)
	}
	options := map[string]int{"ttl_seconds": 600, "overlap_seconds": 30}
	expect(send(http.MethodPost, rotate, oldToken, options), http.StatusForbidden)
	expect(send(http.MethodPost, "/v1/orgs/"+foreign+"/keys/"+oldID+"/rotate", other, options), http.StatusNotFound)
	expect(send(http.MethodPost, rotate, owner, map[string]int{"ttl_seconds": 30, "overlap_seconds": 30}), http.StatusBadRequest)
	rotated := send(http.MethodPost, rotate, owner, options)
	replacement := expect(rotated, http.StatusCreated).Data.(map[string]any)
	newID, newToken := replacement["id"].(string), replacement["token"].(string)
	if oldID == newID || oldToken == newToken || replacement["app"] != "echo" || replacement["name"] != "session backend" ||
		len(replacement["scopes"].([]any)) != 1 || replacement["scopes"].([]any)[0] != "sessions:mint" || rotated.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("rotation changed scope or failed to return a fresh non-cacheable credential")
	}
	oldGrant, freshGrant := mint(oldToken), mint(newToken)
	expect(send(http.MethodPost, root+"/apps/second-echo/session-grants", newToken, map[string]any{}), http.StatusNotFound)
	listResponse := send(http.MethodGet, root+"/keys", owner, nil)
	list := expect(listResponse, http.StatusOK).Data.([]any)
	var found bool
	for _, item := range list {
		key := item.(map[string]any)
		if key["id"] == oldID {
			ends, err := time.Parse(time.RFC3339Nano, key["expires_at"].(string))
			if err != nil || time.Until(ends) <= 0 || time.Until(ends) > 30*time.Second || key["rotated_to"] != newID || key["app"] != "echo" || key["last_used_at"] == nil {
				t.Fatal("old key did not retain its app, bounded overlap and successor metadata")
			}
			found = true
		}
	}
	if !found {
		t.Fatal("old key missing from metadata list")
	}
	conflicted := send(http.MethodPost, rotate, owner, options)
	expect(conflicted, http.StatusConflict)
	if strings.Contains(conflicted.Body.String(), newToken) {
		t.Fatal("rotation retry exposed replacement token")
	}

	agent, err := store.Join(ctx, appdir.KindAgent, "rotation-agent", "local", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	dir := appdir.LocalRolloutDirectory{Store: store, App: "echo"}
	_, replica, ok, err := dir.ClaimSlot(ctx, agent, appdir.SlotClaim{ReplicaID: "rotation-worker", Host: "127.0.0.1", Port: 9876})
	if err != nil || !ok {
		t.Fatalf("claim worker: %t %v", ok, err)
	}
	if err := dir.Transition(ctx, agent, replica.ID, appdir.StateStarting, appdir.StateReady); err != nil {
		t.Fatal(err)
	}
	gateway, err := appdir.NewGateway(ctx, appdir.GatewayConfig{Store: store, ID: "rotation-gateway", TTL: time.Minute, SessionGrants: true})
	if err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(ctx) }()
	if _, err := db.Exec(ctx, `UPDATE app_org_service_keys SET expires_at=clock_timestamp()-interval '1 second' WHERE key_id=$1`, oldID); err != nil {
		t.Fatal(err)
	}
	expect(send(http.MethodPost, grantPath, oldToken, map[string]any{}), http.StatusUnauthorized)
	if _, err := gateway.AcquireGrant(ctx, oldGrant, "echo"); !errors.Is(err, appcontrol.ErrSessionGrant) {
		t.Fatalf("unspent grant survived overlap expiry: %v", err)
	}
	lease, err := gateway.AcquireGrant(ctx, freshGrant, "echo")
	if err != nil {
		t.Fatal(err)
	}
	if err := gateway.Release(ctx, lease, "fixture done", false); err != nil {
		t.Fatal(err)
	}
	spentIssuerGrant := mint(newToken)
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() {
			<-start
			results <- send(http.MethodPost, root+"/keys/"+newID+"/rotate", owner, map[string]int{})
		}()
	}
	close(start)
	winner, loser := <-results, <-results
	if winner.Code != http.StatusCreated {
		winner, loser = loser, winner
	}
	winnerKey := expect(winner, http.StatusCreated).Data.(map[string]any)
	expect(loser, http.StatusConflict)
	if _, err := gateway.AcquireGrant(ctx, spentIssuerGrant, "echo"); !errors.Is(err, appcontrol.ErrSessionGrant) {
		t.Fatalf("unspent grant survived immediate rotation: %v", err)
	}
	mint(winnerKey["token"].(string))
	legacy := expect(send(http.MethodPost, root+"/keys", owner,
		map[string]any{"name": "legacy CI", "scopes": []string{"deploy:write", "apps:read"}}), http.StatusCreated).Data.(map[string]any)
	legacyReplacement := expect(send(http.MethodPost, root+"/keys/"+legacy["id"].(string)+"/rotate", owner, map[string]int{}),
		http.StatusCreated).Data.(map[string]any)
	legacyScopes := legacyReplacement["scopes"].([]any)
	if legacyReplacement["app"] != nil || len(legacyScopes) != 2 || legacyScopes[0] != "apps:read" || legacyScopes[1] != "deploy:write" {
		t.Fatal("rotation changed the legacy organization-wide key's scopes")
	}

	auditResponse := send(http.MethodGet, root+"/audit", owner, nil)
	audit := expect(auditResponse, http.StatusOK).Data.([]any)
	byRequest := map[string]map[string]any{}
	for _, item := range audit {
		event := item.(map[string]any)
		byRequest[event["request_id"].(string)] = event
	}
	for _, entry := range []struct {
		response      *httptest.ResponseRecorder
		keyID, result string
	}{{rotated, oldID, "succeeded"}, {conflicted, oldID, "conflict"}, {winner, newID, "succeeded"}, {loser, newID, "conflict"}} {
		event := byRequest[entry.response.Header().Get("X-Request-ID")]
		if event["result"] != entry.result || event["action"] != "service_key.rotate" || event["target"] != entry.keyID ||
			event["actor_id"] != "rotation-owner" {
			t.Fatalf("rotation audit did not match request and result: %v", event)
		}
	}
	for _, token := range []string{oldToken, newToken, winnerKey["token"].(string)} {
		contents := listResponse.Body.String() + auditResponse.Body.String()
		if strings.Contains(contents, token) || strings.Contains(contents, fmt.Sprintf("%x", sha256.Sum256([]byte(token)))) {
			t.Fatal("key metadata or audit exposed a credential")
		}
	}
}
