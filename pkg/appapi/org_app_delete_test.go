package appapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appregistry"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type recordingRemover struct {
	appregistry.StaticIssuer
	removed []appdir.OrgAppRef
	fail    bool
}

func (r *recordingRemover) RemoveRepository(_ context.Context, org, app string) error {
	if r.fail {
		return errors.New("registry unavailable")
	}
	r.removed = append(r.removed, appdir.OrgAppRef{Org: org, App: app})
	return nil
}

// TestPgOrgAppDeleteRouteAndRepositoryRemoval: DELETE confirms retirement for an app with
// nothing running, a viewer-scoped key cannot delete, and the sweep removes the retired app's
// platform repository once, keeping it queued while removal fails.
func TestPgOrgAppDeleteRouteAndRepositoryRemoval(t *testing.T) {
	store, _ := pilotTestStoreWithDSN(t)
	ctx := t.Context()
	if err := store.Migrate(ctx, allAppMigrations(t)...); err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.IssueLocalIdentity(ctx, "del-owner", "del-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "delete")
	if err != nil {
		t.Fatal(err)
	}
	deployer, err := store.IssueOrgServiceKey(ctx, owner, org.ID, "ci", []string{appdir.OrgWriteDeploy}, 3600)
	if err != nil {
		t.Fatal(err)
	}
	api, err := New(store, strings.Repeat("a", 32), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalOrganizations(bytes.Repeat([]byte{7}, 32)); err != nil {
		t.Fatal(err)
	}
	layout := appregistry.Layout{Registry: "127.0.0.1:5000", Prefix: "sema"}
	remover := &recordingRemover{StaticIssuer: appregistry.StaticIssuer{Layout: layout, Username: "u", Password: "p"}, fail: true}
	if err := api.EnableRegistryPush(remover, layout); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.Handler())
	defer server.Close()
	call := func(method, path, token string, body any) (int, []byte) {
		t.Helper()
		var payload []byte
		if body != nil {
			payload, _ = json.Marshal(body)
		}
		req, _ := http.NewRequestWithContext(ctx, method, server.URL+path, bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		return resp.StatusCode, buf.Bytes()
	}
	raw, err := os.ReadFile("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	if code, body := call(http.MethodPut, "/v1/orgs/"+org.ID+"/apps/echo", owner, map[string]any{"spec": json.RawMessage(raw)}); code != http.StatusOK {
		t.Fatalf("deploy: %d %s", code, body)
	}
	appPath := "/v1/orgs/" + org.ID + "/apps/echo"
	if code, _ := call(http.MethodDelete, appPath, deployer.Token, nil); code != http.StatusForbidden {
		t.Fatalf("deploy key delete got HTTP %d", code)
	}
	code, body := call(http.MethodDelete, appPath, owner, nil)
	var reply struct {
		Data appdir.OrgAppDeletion `json:"data"`
	}
	if err := json.Unmarshal(body, &reply); err != nil || code != http.StatusOK || reply.Data.Phase != "deleted" {
		t.Fatalf("delete: %d %s", code, body)
	}
	if code, body := call(http.MethodGet, appPath+"/deletion", owner, nil); code != http.StatusOK || !strings.Contains(string(body), `"phase":"deleted"`) {
		t.Fatalf("deletion status: %d %s", code, body)
	}
	// A failing registry keeps the repository queued; the next pass removes it once.
	api.reconcileOrgAppDeletions(ctx)
	if pending, _ := store.PendingRepositoryDeletions(ctx, 10); len(pending) != 1 {
		t.Fatalf("a failed removal left the queue: %v", pending)
	}
	remover.fail = false
	api.reconcileOrgAppDeletions(ctx)
	api.reconcileOrgAppDeletions(ctx)
	if len(remover.removed) != 1 || remover.removed[0] != (appdir.OrgAppRef{Org: org.ID, App: "echo"}) {
		t.Fatalf("removed = %v", remover.removed)
	}
	if pending, _ := store.PendingRepositoryDeletions(ctx, 10); len(pending) != 0 {
		t.Fatalf("pending after removal: %v", pending)
	}
}
