package appapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type fakeStore struct {
	keys map[string]string
	apps map[string]appdir.AppRecord
}

func (f *fakeStore) CreateTenant(_ context.Context, tenant string) (string, error) {
	key := "sk_" + tenant + strings.Repeat("x", 20)
	f.keys[key] = tenant
	return key, nil
}

func (f *fakeStore) TenantForKey(_ context.Context, key string) (string, error) {
	if t, ok := f.keys[key]; ok {
		return t, nil
	}
	return "", appdir.ErrUnauthorized
}

func (f *fakeStore) Deploy(_ context.Context, tenant, app string, spec json.RawMessage, digest string, auth []byte) (appdir.AppRecord, error) {
	rec, ok := f.apps[app]
	if ok && rec.TenantID != tenant {
		return appdir.AppRecord{}, appdir.ErrForbidden
	}
	if !ok || rec.SpecSHA256 != digest {
		rec.Version++
	}
	rec.App, rec.TenantID, rec.Spec, rec.SpecSHA256, rec.State, rec.RegistryAuth = app, tenant, spec, digest, "active", auth
	f.apps[app] = rec
	return rec, nil
}

func (f *fakeStore) App(_ context.Context, app string) (appdir.AppRecord, error) {
	if rec, ok := f.apps[app]; ok {
		return rec, nil
	}
	return appdir.AppRecord{}, appdir.ErrNotFound
}

func (f *fakeStore) Apps(_ context.Context, tenant string) ([]appdir.AppRecord, error) {
	var out []appdir.AppRecord
	for _, rec := range f.apps {
		if rec.TenantID == tenant {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (f *fakeStore) DeleteApp(_ context.Context, tenant, app string) error {
	rec := f.apps[app]
	rec.State = "deleted"
	f.apps[app] = rec
	return nil
}

func (f *fakeStore) Status(context.Context, string) (appdir.AppStatus, error) {
	return appdir.AppStatus{Replicas: map[string]int{"ready": 1}}, nil
}

func (f *fakeStore) UsageTotals(context.Context, string) ([]appdir.UsageTotal, error) {
	return []appdir.UsageTotal{{App: "echo", Sessions: 1}}, nil
}

func (f *fakeStore) Logs(context.Context, string) ([]appdir.ReplicaLog, error) { return nil, nil }

const admin = "admin-token-0123456789abcdef0123456789"

func newServer(t *testing.T, secret []byte) (http.Handler, *fakeStore) {
	t.Helper()
	store := &fakeStore{keys: map[string]string{}, apps: map[string]appdir.AppRecord{}}
	s, err := New(store, admin, secret, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s.Handler(), store
}

func call(t *testing.T, h http.Handler, method, path, token string, body any) (int, envelope, string) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var env envelope
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	return rec.Code, env, rec.Body.String()
}

func echoSpec(t *testing.T) json.RawMessage {
	t.Helper()
	data, err := os.ReadFile("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func tenantKey(t *testing.T, h http.Handler, name string) string {
	t.Helper()
	code, env, body := call(t, h, "POST", "/v1/tenants", admin, map[string]string{"tenant": name})
	if code != http.StatusCreated {
		t.Fatalf("create tenant %d %s", code, body)
	}
	return env.Data.(map[string]any)["key"].(string)
}

func TestTenantCreationNeedsTheAdminToken(t *testing.T) {
	h, _ := newServer(t, nil)
	if code, _, _ := call(t, h, "POST", "/v1/tenants", "wrong", map[string]string{"tenant": "acme"}); code != http.StatusUnauthorized {
		t.Fatalf("code %d", code)
	}
	if code, _, _ := call(t, h, "POST", "/v1/tenants", admin, map[string]string{"tenant": "Bad Name"}); code != http.StatusBadRequest {
		t.Fatalf("code %d", code)
	}
	if key := tenantKey(t, h, "acme"); !strings.HasPrefix(key, "sk_") {
		t.Fatalf("key %q", key)
	}
}

func TestDeployValidatesAndIsolatesTenants(t *testing.T) {
	h, store := newServer(t, nil)
	acme, other := tenantKey(t, h, "acme"), tenantKey(t, h, "other")
	spec := echoSpec(t)
	if code, _, _ := call(t, h, "PUT", "/v1/apps/echo", "", map[string]any{"spec": spec}); code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated deploy %d", code)
	}
	if code, _, _ := call(t, h, "PUT", "/v1/apps/not-echo", acme, map[string]any{"spec": spec}); code != http.StatusBadRequest {
		t.Fatalf("name mismatch %d", code)
	}
	if code, _, _ := call(t, h, "PUT", "/v1/apps/echo", acme, map[string]any{"spec": map[string]any{"name": "echo"}}); code != http.StatusBadRequest {
		t.Fatalf("invalid spec %d", code)
	}
	code, env, body := call(t, h, "PUT", "/v1/apps/echo", acme, map[string]any{"spec": spec})
	if code != http.StatusOK || env.Data.(map[string]any)["session_path"] != "/v1/apps/echo/sessions" {
		t.Fatalf("deploy %d %s", code, body)
	}
	if code, _, _ := call(t, h, "PUT", "/v1/apps/echo", other, map[string]any{"spec": spec}); code != http.StatusConflict {
		t.Fatalf("name takeover %d", code)
	}
	for _, path := range []string{"/v1/apps/echo", "/v1/apps/echo/logs"} {
		if code, _, _ := call(t, h, "GET", path, other, nil); code != http.StatusNotFound {
			t.Fatalf("cross-tenant read of %s: %d", path, code)
		}
	}
	if code, _, _ := call(t, h, "DELETE", "/v1/apps/echo", other, nil); code != http.StatusNotFound {
		t.Fatalf("cross-tenant delete %d", code)
	}
	if code, env, _ := call(t, h, "GET", "/v1/apps/echo", acme, nil); code != http.StatusOK || env.Data.(map[string]any)["status"] == nil {
		t.Fatalf("status %d", code)
	}
	if code, _, _ := call(t, h, "DELETE", "/v1/apps/echo", acme, nil); code != http.StatusOK || store.apps["echo"].State != "deleted" {
		t.Fatalf("delete %d", code)
	}
}

func TestRegistryCredentialsAreSealedAndNeverReturned(t *testing.T) {
	auth := map[string]string{"server": "registry.example", "username": "u", "token": "very-secret-token"}
	h, _ := newServer(t, nil)
	key := tenantKey(t, h, "acme")
	if code, _, _ := call(t, h, "PUT", "/v1/apps/echo", key, map[string]any{"spec": echoSpec(t), "registry_auth": auth}); code != http.StatusBadRequest {
		t.Fatalf("stored credentials without an operator key: %d", code)
	}
	h, store := newServer(t, bytes.Repeat([]byte{3}, 32))
	key = tenantKey(t, h, "acme")
	code, _, body := call(t, h, "PUT", "/v1/apps/echo", key, map[string]any{"spec": echoSpec(t), "registry_auth": auth})
	if code != http.StatusOK || strings.Contains(body, "very-secret-token") || !strings.Contains(body, `"private_registry":true`) {
		t.Fatalf("deploy with credentials %d %s", code, body)
	}
	if bytes.Contains(store.apps["echo"].RegistryAuth, []byte("very-secret-token")) {
		t.Fatal("credentials stored in the clear")
	}
	if _, _, body := call(t, h, "GET", "/v1/apps/echo", key, nil); strings.Contains(body, "very-secret-token") {
		t.Fatal("credentials returned by the API")
	}
}
