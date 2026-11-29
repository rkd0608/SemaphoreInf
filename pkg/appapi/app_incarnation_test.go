package appapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5" //nolint:depguard // test fixture reads the private schema

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// ADR-121 acceptance on PostgreSQL through the HTTP API: a deleted app's name is reusable only
// after its delete and repository removal complete, in the same organization; the new app gets a
// new app_id; the old app's keys and secret versions are dead; its history does not show under
// the new app; the usage export names the incarnation.
func TestPgDeletedAppNameIsReusedAsANewIncarnation(t *testing.T) {
	store, dsn := pilotTestStoreWithDSN(t)
	ctx := t.Context()
	if err := store.Migrate(ctx, allAppMigrations(t)...); err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(ctx) }()
	api, err := New(store, strings.Repeat("o", 32), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalOrganizations(bytes.Repeat([]byte{9}, 32)); err != nil {
		t.Fatal(err)
	}
	handler := api.Handler()
	send := func(method, path, token string, body any, want int) map[string]any {
		t.Helper()
		data, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, bytes.NewReader(data)).WithContext(ctx)
		r.Header.Set("Authorization", "Bearer "+token)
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
	owner, _, err := store.IssueLocalIdentity(ctx, "inc-owner", "inc-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	stranger, _, err := store.IssueLocalIdentity(ctx, "inc-stranger", "inc-stranger@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "incarnations")
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.CreateOrganization(ctx, stranger, "elsewhere")
	if err != nil {
		t.Fatal(err)
	}
	root := "/v1/orgs/" + org.ID
	var spec map[string]any
	if err := json.Unmarshal(echoSpec(t), &spec); err != nil {
		t.Fatal(err)
	}
	spec["name"] = "reborn"
	first := send(http.MethodPut, root+"/apps/reborn", owner, map[string]any{"spec": spec}, http.StatusOK)
	firstID, _ := first["app_id"].(string)
	if !strings.HasPrefix(firstID, "app_") {
		t.Fatalf("first incarnation has no app_id: %v", first)
	}
	key := send(http.MethodPost, root+"/keys", owner, map[string]any{"name": "backend", "app": "reborn", "scopes": []string{"sessions:mint"}, "ttl_seconds": 3600}, http.StatusCreated)
	version := send(http.MethodPost, root+"/secrets/api-token/versions", owner, map[string]any{"app": "reborn", "value": "old-secret"}, http.StatusCreated)
	versionID, _ := version["id"].(string)
	if versionID == "" {
		t.Fatalf("secret version: %v", version)
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	oldOp, err := store.StageOrgDeployment(ctx, owner, org.ID, "reborn", "old-operation", raw, first["spec_sha256"].(string), nil)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := store.Join(ctx, appdir.KindAgent, "inc-agent", "local", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	gateway, err := store.Join(ctx, appdir.KindGateway, "inc-gateway", "local", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	recordUsage := func(id, revision string, offset int) {
		t.Helper()
		if _, err := db.Exec(ctx, `
INSERT INTO app_replicas (replica_id,app,spec_sha256,agent_id,agent_epoch,endpoint,capacity,restart_after_session,state,org_revision_id)
VALUES ($1,'reborn','test-digest',$2,$3,'http://localhost:1',1,true,'removed',$4)`, id, agent.ID, agent.Epoch, revision); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, `
WITH fixture AS (
  INSERT INTO app_sessions (session_id,tenant_id,app,replica_id,generation,gateway_id,gateway_epoch,state,admitted_at,started_at,ended_at,end_reason,org_revision_id)
  VALUES ($1,$2,'reborn',$1,1,$3,$4,'ended',now()-make_interval(secs=>$6),now()-make_interval(secs=>$6),now(),'client_disconnected',$5)
  RETURNING session_id,tenant_id,app,replica_id,started_at,ended_at,end_reason
)
INSERT INTO app_usage (session_id,tenant_id,app,replica_id,started_at,ended_at,session_minutes,reason)
SELECT session_id,tenant_id,app,replica_id,started_at,ended_at,1,end_reason FROM fixture`,
			id, org.ID, gateway.ID, gateway.Epoch, revision, offset); err != nil {
			t.Fatal(err)
		}
	}
	oldRevision := first["active_revision_id"].(string)
	recordUsage("old-session", oldRevision, 10)

	// Delete: nothing runs, so it is confirmed at once and the old app is retired.
	send(http.MethodDelete, root+"/apps/reborn", owner, nil, http.StatusOK)
	send(http.MethodPost, root+"/apps/reborn/session-grants", key["token"].(string), map[string]int{"max_duration_s": 0}, http.StatusUnauthorized)
	var sealed []byte
	var disabled bool
	if err := db.QueryRow(ctx, `SELECT sealed, disabled_at IS NOT NULL FROM app_org_secret_versions WHERE version_id=$1`, versionID).Scan(&sealed, &disabled); err != nil {
		t.Fatal(err)
	}
	if len(sealed) != 0 || !disabled {
		t.Fatalf("old secret version not erased: %d bytes, disabled %v", len(sealed), disabled)
	}
	// Simulate an app retired by the pre-migration delete path. Reapplying the idempotent
	// migration erases its old secret and revokes its still-present app-bound key.
	if _, err := db.Exec(ctx, `UPDATE app_org_service_keys SET revoked_at=NULL WHERE key_id=$1`, key["id"]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `UPDATE app_org_secret_versions SET sealed='legacy-value',disabled_at=NULL WHERE version_id=$1`, versionID); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx, "../../infra/migrations/0077_app_incarnations.sql"); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, `SELECT octet_length(sealed)=0 AND disabled_at IS NOT NULL FROM app_org_secret_versions WHERE version_id=$1`, versionID).Scan(&disabled); err != nil || !disabled {
		t.Fatalf("legacy secret erased: %v %v", disabled, err)
	}
	var revoked bool
	if err := db.QueryRow(ctx, `SELECT revoked_at IS NOT NULL FROM app_org_service_keys WHERE key_id=$1`, key["id"]).Scan(&revoked); err != nil || !revoked {
		t.Fatalf("legacy key revoked: %v %v", revoked, err)
	}
	// Another organization can never take the name.
	send(http.MethodPut, "/v1/orgs/"+other.ID+"/apps/reborn", stranger, map[string]any{"spec": spec}, http.StatusConflict)
	// With no platform registry the sweep frees the name at once.
	api.reconcileOrgAppDeletions(ctx)
	second := send(http.MethodPut, root+"/apps/reborn", owner, map[string]any{"spec": spec}, http.StatusOK)
	secondID, _ := second["app_id"].(string)
	if !strings.HasPrefix(secondID, "app_") || secondID == firstID || second["state"] != "active" {
		t.Fatalf("recreated app: %v (first %s)", second, firstID)
	}
	// The old key still does not mint for the new app; the old secret version cannot be bound.
	send(http.MethodPost, root+"/apps/reborn/session-grants", key["token"].(string), map[string]int{"max_duration_s": 0}, http.StatusUnauthorized)
	var bound int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM app_org_secret_bindings WHERE org_id=$1 AND app='reborn'`, org.ID).Scan(&bound); err != nil || bound != 0 {
		t.Fatalf("bindings carried over: %d %v", bound, err)
	}
	// The old incarnation's history is not the new app's: its revision is not found under the
	// name, and rolling back to it is refused.
	if oldRevision == "" || oldRevision == second["active_revision_id"] {
		t.Fatalf("revisions: first %v second %v", first["active_revision_id"], second["active_revision_id"])
	}
	send(http.MethodGet, root+"/apps/reborn/revisions/"+oldRevision, owner, nil, http.StatusNotFound)
	newRevision := second["active_revision_id"].(string)
	send(http.MethodGet, root+"/apps/reborn/revisions/"+newRevision, owner, nil, http.StatusOK)
	send(http.MethodGet, root+"/apps/reborn/deployments/"+oldOp.ID, owner, nil, http.StatusNotFound)
	if _, err := store.StageOrgDeployment(ctx, owner, org.ID, "reborn", "old-operation", raw, first["spec_sha256"].(string), nil); !errors.Is(err, appdir.ErrOrgConflict) {
		t.Fatalf("reused deployment idempotency key: %v", err)
	}
	if _, err := store.StageOrgRollback(ctx, owner, org.ID, "reborn", "rollback-to-old", oldRevision); !errors.Is(err, appdir.ErrNotFound) {
		t.Fatalf("rollback to the old incarnation: %v", err)
	}
	var incarnations int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM app_incarnations WHERE org_id=$1 AND app='reborn' AND deleted_at IS NOT NULL`, org.ID).Scan(&incarnations); err != nil || incarnations != 1 {
		t.Fatalf("closed incarnations: %d %v", incarnations, err)
	}
	recordUsage("new-session", newRevision, 0)
	now := time.Now().UTC().Truncate(time.Microsecond)
	for _, scope := range []string{"", "reborn"} {
		report, err := store.OrgUsageWindow(ctx, owner, org.ID, scope, now.Add(-time.Minute), now.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, row := range report.Sessions {
			got[row.SessionID] = row.AppID
		}
		if got["new-session"] != secondID || (scope == "" && (len(got) != 2 || got["old-session"] != firstID)) ||
			(scope != "" && len(got) != 1) {
			t.Fatalf("usage scope %q: %v", scope, got)
		}
	}
	var eventID string
	if err := db.QueryRow(ctx, `SELECT fields->>'app_id' FROM app_events WHERE kind='session.admitted' AND subject='new-session'`).Scan(&eventID); err != nil || eventID != secondID {
		t.Fatalf("event incarnation = %q: %v", eventID, err)
	}
	audit, err := store.OrgAudit(ctx, owner, org.ID)
	if err != nil {
		t.Fatal(err)
	}
	var deployedIDs []string
	for _, event := range audit {
		if event.Action == "app.deploy" && event.Target == "reborn" {
			deployedIDs = append(deployedIDs, event.AppID)
		}
	}
	if len(deployedIDs) != 2 || deployedIDs[0] != secondID || deployedIDs[1] != firstID {
		t.Fatalf("deploy audit IDs: %v", deployedIDs)
	}
}

func TestPgNameReuseWaitsForTheDeleteToComplete(t *testing.T) {
	store := pilotTestStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := store.Migrate(ctx, allAppMigrations(t)...); err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.IssueLocalIdentity(ctx, "wait-owner", "wait-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "waiting")
	if err != nil {
		t.Fatal(err)
	}
	api, err := New(store, strings.Repeat("o", 32), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalOrganizations(bytes.Repeat([]byte{9}, 32)); err != nil {
		t.Fatal(err)
	}
	handler := api.Handler()
	call := func(method, path string, body any) int {
		data, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, bytes.NewReader(data)).WithContext(ctx)
		r.Header.Set("Authorization", "Bearer "+owner)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, r)
		return response.Code
	}
	var spec map[string]any
	if err := json.Unmarshal(echoSpec(t), &spec); err != nil {
		t.Fatal(err)
	}
	spec["name"] = "patient"
	root := "/v1/orgs/" + org.ID + "/apps/patient"
	if code := call(http.MethodPut, root, map[string]any{"spec": spec}); code != http.StatusOK {
		t.Fatalf("deploy: %d", code)
	}
	if code := call(http.MethodDelete, root, nil); code != http.StatusOK {
		t.Fatalf("delete: %d", code)
	}
	// Deleted, but the repository is not yet marked removed: the name is not free.
	if code := call(http.MethodPut, root, map[string]any{"spec": spec}); code != http.StatusConflict {
		t.Fatalf("reuse before repository removal: %d", code)
	}
	if err := store.AuthorizeRegistryPush(ctx, owner, org.ID, "patient"); !errors.Is(err, appdir.ErrOrgConflict) {
		t.Fatalf("push credential during cleanup: %v", err)
	}
	pending, err := store.PendingRepositoryDeletions(ctx, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %v: %v", pending, err)
	}
	started, finish := make(chan struct{}), make(chan struct{})
	removed := make(chan error, 1)
	go func() {
		removed <- store.RemoveRetiredRepository(ctx, pending[0], func(ctx context.Context, _, _ string) error {
			close(started)
			select {
			case <-finish:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	select {
	case <-started:
	case err := <-removed:
		t.Fatalf("cleanup did not start: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	unexpectedRemoval := errors.New("stale cleanup invoked the remover")
	mustSkip := func(context.Context, string, string) error { return unexpectedRemoval }
	if err := store.RemoveRetiredRepository(ctx, pending[0], mustSkip); err != nil {
		t.Fatal(err)
	}
	close(finish)
	if err := <-removed; err != nil {
		t.Fatal(err)
	}
	if code := call(http.MethodPut, root, map[string]any{"spec": spec}); code != http.StatusOK {
		t.Fatalf("reuse after repository removal: %d", code)
	}
	if err := store.RemoveRetiredRepository(ctx, pending[0], mustSkip); err != nil {
		t.Fatal(err)
	}
}
