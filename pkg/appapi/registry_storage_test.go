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

	"github.com/semaphoreinf/platform/pkg/appregistry"
)

// meteredIssuer is a local issuer that also reports storage, like the ECR issuer.
type meteredIssuer struct {
	*appregistry.StaticIssuer
	used int64
	err  error
	apps []string
}

func (m *meteredIssuer) OrgStorageBytes(_ context.Context, _ string, apps []string) (int64, error) {
	m.apps = apps
	return m.used, m.err
}

// ADR-118 §6 with the user's 100 GiB default (2026-11-29): a push credential is refused once the
// organization's images reach its cap, an operator can raise or reset the cap, and an unreadable
// usage refuses rather than allowing an unbounded push.
func TestPgRegistryPushRefusedPastTheStorageCap(t *testing.T) {
	store, _ := pilotTestStoreWithDSN(t)
	ctx := t.Context()
	if err := store.Migrate(ctx, allAppMigrations(t)...); err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.IssueLocalIdentity(ctx, "cap-owner", "cap-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "capped")
	if err != nil {
		t.Fatal(err)
	}
	const operator = "operator-token-for-registry-cap-test"
	api, err := New(store, operator, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalOrganizations(bytes.Repeat([]byte{7}, 32)); err != nil {
		t.Fatal(err)
	}
	layout := appregistry.Layout{Registry: "127.0.0.1:5000", Prefix: "sema"}
	static, err := appregistry.NewStaticIssuer(layout, "push-user", "push-pass")
	if err != nil {
		t.Fatal(err)
	}
	issuer := &meteredIssuer{StaticIssuer: static}
	if err := api.EnableRegistryPush(issuer, layout); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.Handler())
	defer server.Close()
	call := func(method, path, token string, body any) (int, string) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequestWithContext(ctx, method, server.URL+path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		return resp.StatusCode, buf.String()
	}
	var spec map[string]any
	if err := json.Unmarshal(echoSpec(t), &spec); err != nil {
		t.Fatal(err)
	}
	spec["name"] = "kept"
	if code, body := call(http.MethodPut, "/v1/orgs/"+org.ID+"/apps/kept", owner, map[string]any{"spec": spec}); code != http.StatusOK {
		t.Fatalf("deploy: %d %s", code, body)
	}
	cred := "/v1/orgs/" + org.ID + "/apps/kept/registry-credentials"
	limit := "/v1/operator/orgs/" + org.ID + "/registry-limit"

	issuer.used = appregistry.DefaultOrgStorageBytes - 1
	if code, body := call(http.MethodPost, cred, owner, nil); code != http.StatusOK {
		t.Fatalf("below the default cap: %d %s", code, body)
	}
	if len(issuer.apps) != 1 || issuer.apps[0] != "kept" {
		t.Fatalf("usage summed over %v, want the organization's apps", issuer.apps)
	}
	issuer.used = appregistry.DefaultOrgStorageBytes
	if code, body := call(http.MethodPost, cred, owner, nil); code != http.StatusConflict || !strings.Contains(body, "100.0 GiB registry storage") {
		t.Fatalf("at the default cap: %d %s", code, body)
	}
	if code, _ := call(http.MethodPut, limit, owner, map[string]int64{"max_bytes": 200 << 30}); code != http.StatusUnauthorized {
		t.Fatalf("a non-operator set the cap: %d", code)
	}
	if code, body := call(http.MethodPut, limit, operator, map[string]int64{"max_bytes": 200 << 30}); code != http.StatusOK {
		t.Fatalf("operator raise: %d %s", code, body)
	}
	if code, body := call(http.MethodPost, cred, owner, nil); code != http.StatusOK {
		t.Fatalf("under a raised cap: %d %s", code, body)
	}
	if code, body := call(http.MethodPut, limit, operator, map[string]int64{"max_bytes": 0}); code != http.StatusOK {
		t.Fatalf("operator reset: %d %s", code, body)
	}
	if code, _ := call(http.MethodPost, cred, owner, nil); code != http.StatusConflict {
		t.Fatalf("after reset to the default: %d", code)
	}
	if code, _ := call(http.MethodPut, limit, operator, map[string]int64{"max_bytes": -1}); code != http.StatusBadRequest {
		t.Fatalf("negative cap: %d", code)
	}
	issuer.used, issuer.err = 0, errors.New("ECR unavailable")
	if code, _ := call(http.MethodPost, cred, owner, nil); code != http.StatusServiceUnavailable {
		t.Fatalf("unreadable usage: %d", code)
	}
}
