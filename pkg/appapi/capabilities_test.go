package appapi

import (
	"bytes"
	"net/http"
	"testing"
)

func TestPgCapabilitiesAreScopedAndDisabledExplicitly(t *testing.T) {
	store := pilotTestStore(t)
	if err := store.Migrate(t.Context(), allAppMigrations(t)...); err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.IssueLocalIdentity(t.Context(), "cap-owner", "cap@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(t.Context(), owner, "capabilities")
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := store.IssueLocalIdentity(t.Context(), "cap-other", "other@example.test")
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnableLocalOrganizations(bytes.Repeat([]byte{19}, 32)); err != nil {
		t.Fatal(err)
	}
	path := "/v1/orgs/" + org.ID + "/capabilities"
	code, env, raw := call(t, s.Handler(), http.MethodGet, path, owner, nil)
	if code != 200 || env.Data.(map[string]any)["model_apis"] != false {
		t.Fatalf("capabilities %d %s", code, raw)
	}
	for _, token := range []string{"", other} {
		code, _, raw := call(t, s.Handler(), http.MethodGet, path, token, nil)
		if code != 401 && code != 404 && code != 403 {
			t.Fatalf("foreign capabilities %d %s", code, raw)
		}
	}
}
