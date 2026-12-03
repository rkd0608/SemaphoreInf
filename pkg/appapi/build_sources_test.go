package appapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/buildsource"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func TestPgBuildSourceReservationAndRegistryRetirement(t *testing.T) {
	store, dsn := pilotTestStoreWithDSN(t)
	ctx := t.Context()
	if err := store.Migrate(ctx, allAppMigrations(t)...); err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.IssueLocalIdentity(ctx, "source-owner", "source-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "source")
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := store.IssueLocalIdentity(ctx, "source-other", "source-other@example.test")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := store.CreateOrganization(ctx, other, "foreign source")
	if err != nil {
		t.Fatal(err)
	}
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, "Dockerfile"), []byte("FROM scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := buildsource.Capture(ctx, project, "Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snapshot.Close() }()
	request := appdir.BuildSourceRequest{Source: snapshot.Manifest(), Spec: echoSpec(t)}
	sourceDigest, err := request.Source.Digest()
	if err != nil {
		t.Fatal(err)
	}
	api, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalOrganizations(bytes.Repeat([]byte{17}, 32)); err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalManagedDeployments(); err != nil {
		t.Fatal(err)
	}
	handler := api.Handler()
	root := "/v1/orgs/" + org.ID + "/apps/echo"
	register := func(key string, request appdir.BuildSourceRequest, status int) appdir.OrgManagedDeployment {
		t.Helper()
		raw, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, root+"/deploy-operations/source", bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+owner)
		req.Header.Set("Idempotency-Key", key)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		var body struct{ Data appdir.OrgManagedDeployment }
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if response.Code != status {
			t.Fatalf("register: %d %s", response.Code, response.Body)
		}
		if status == http.StatusAccepted && response.Header().Get("Location") != root+"/deploy-operations/"+body.Data.ID {
			t.Fatal("registration Location missing")
		}
		return body.Data
	}
	initial := register("source", request, http.StatusAccepted)
	if initial.RevisionID != "" || initial.AppID != "" || initial.Committed || initial.SourceSHA256 != sourceDigest || initial.Reason != "awaiting_source" {
		t.Fatalf("pre-revision source receipt %+v", initial)
	}
	if _, err := store.App(ctx, "echo"); !errors.Is(err, appdir.ErrNotFound) {
		t.Fatal("registration created an app", err)
	}
	if retry := register("source", request, http.StatusAccepted); retry.ID != initial.ID {
		t.Fatal("source replay duplicated the operation")
	}
	changed := request
	changed.Source.Files = append([]buildsource.File{}, request.Source.Files...)
	changed.Source.Files[0].Executable = true
	register("source", changed, http.StatusConflict)
	if _, err := store.RegisterBuildSource(ctx, other, foreign.ID, "echo", "foreign", request); !errors.Is(err, appdir.ErrOrgConflict) {
		t.Fatal("foreign source reservation won a held target", err)
	}
	if code, _, raw := call(t, handler, http.MethodPut, root, owner, map[string]any{"spec": json.RawMessage(request.Spec)}); code != http.StatusConflict {
		t.Fatalf("legacy create bypassed reservation: %d %s", code, raw)
	}
	if _, err := store.BeginRegistryPush(ctx, owner, org.ID, "echo"); !errors.Is(err, appdir.ErrOrgConflict) {
		t.Fatal("source VM could obtain legacy push access", err)
	}
	restarted, err := appdir.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	status, err := restarted.ManagedDeployment(ctx, owner, org.ID, "echo", initial.ID)
	if err != nil || status.SourceSHA256 != sourceDigest {
		t.Fatalf("source receipt lost after restart: %+v %v", status, err)
	}
	if err := restarted.ReconcileManagedDeployments(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if op, err := restarted.CancelManagedDeployment(ctx, owner, org.ID, "echo", initial.ID); err != nil || op.State != "cancelled" {
			t.Fatalf("pre-creation cancellation: %+v %v", op, err)
		}
	}
	// A confirmed cancellation releases the name; the old operation remains terminal.
	if code, _, raw := call(t, handler, http.MethodPut, root, owner, map[string]any{"spec": json.RawMessage(request.Spec)}); code != http.StatusOK {
		t.Fatalf("create after cancellation: %d %s", code, raw)
	}
	access, err := store.BeginRegistryPush(ctx, owner, org.ID, "echo")
	if err != nil || access.ID == "" || time.Until(access.ExpiresAt) < 23*time.Hour {
		t.Fatalf("ambiguous issuance intent missing: %+v %v", access, err)
	}
	// Model a credential issued just before deletion, followed by a lost issuer response.
	deleted, err := store.DeleteOrgApp(ctx, owner, org.ID, "echo")
	if err != nil || deleted.Phase != "deleted" {
		t.Fatalf("delete: %+v %v", deleted, err)
	}
	pending, err := store.PendingRepositoryDeletions(ctx, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending repository: %+v %v", pending, err)
	}
	calls := 0
	remove := func(_ context.Context, _, _ string) error { calls++; return nil }
	if err := store.RemoveRetiredRepository(ctx, pending[0], remove); err != nil || calls != 0 {
		t.Fatal("retirement ignored uncertain access", err)
	}
	register("during-retirement", request, http.StatusConflict)
	// Trusted issuer readback narrows the bound, then confirmed expiry permits retirement.
	if err := store.RecordRegistryPushExpiry(ctx, org.ID, "echo", access.ID, time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := store.RemoveRetiredRepository(ctx, pending[0], remove); err != nil || calls != 1 {
		t.Fatal("expired access did not release retirement", err)
	}
	retired := register("retired", request, http.StatusAccepted)
	if retired.AppID == "" || retired.AppID == initial.AppID {
		t.Fatal("retired identity was not bound")
	}
	if _, err := store.CancelManagedDeployment(ctx, owner, org.ID, "echo", retired.ID); err != nil {
		t.Fatal(err)
	}
	if retry := register("source", request, http.StatusAccepted); retry.ID != initial.ID || retry.State != "cancelled" {
		t.Fatal("old registration was rebound to a later incarnation")
	}
	key, err := store.IssueOrgServiceKey(ctx, owner, org.ID, "source-revocation", []string{appdir.OrgWriteDeploy}, 60)
	if err != nil {
		t.Fatal(err)
	}
	revoked, err := store.RegisterBuildSource(ctx, key.Token, org.ID, "echo", "revoked-source", request)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RevokeOrgServiceKey(ctx, owner, org.ID, key.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.ReconcileManagedDeployments(ctx); err != nil {
		t.Fatal(err)
	}
	if op, err := store.ManagedDeployment(ctx, owner, org.ID, "echo", revoked.ID); err != nil || op.State != "failed" || op.Reason != "actor_scope_changed" {
		t.Fatalf("revoked source remained eligible: %+v %v", op, err)
	}
	for _, app := range []string{"pendinga", "pendingb", "pendingc"} {
		next := request
		spec, err := appspec.Parse(request.Spec)
		if err != nil {
			t.Fatal(err)
		}
		spec.Name = app
		next.Spec, err = json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		_, err = store.RegisterBuildSource(ctx, owner, org.ID, app, app, next)
		if app == "pendingc" {
			if !errors.Is(err, appdir.ErrBuildSourceQuota) {
				t.Fatal("pending source quota was bypassed", err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
	}
}
