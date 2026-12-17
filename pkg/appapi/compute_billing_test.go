package appapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Plan 39 B8: only the operator sets GPU prices and an organization's charging start; prices
// below the 40% margin floor and starts in the past are refused.
func TestPgOperatorSetsGPUPricesAndComputeBilling(t *testing.T) {
	store, _ := pilotTestStoreWithDSN(t)
	ctx := t.Context()
	if err := store.Migrate(ctx, allAppMigrations(t)...); err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.IssueLocalIdentity(ctx, "b8-owner", "b8-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "b8-billed")
	if err != nil {
		t.Fatal(err)
	}
	const operator = "operator-token-for-compute-billing-test"
	api, err := New(store, operator, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalOrganizations(bytes.Repeat([]byte{7}, 32)); err != nil {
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
	later := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	price := map[string]any{"gpu_type": "H100", "micros_per_gpu_hour": 3_000_000, "cost_micros_per_gpu_hour": 1_500_000, "effective_from": later}
	cases := []struct {
		name, method, path, token string
		body                      any
		want                      int
	}{
		{"member cannot price", http.MethodPost, "/v1/operator/gpu-prices", owner, price, http.StatusUnauthorized},
		{"operator prices", http.MethodPost, "/v1/operator/gpu-prices", operator, price, http.StatusCreated},
		{"same type and time", http.MethodPost, "/v1/operator/gpu-prices", operator, price, http.StatusConflict},
		{"below the margin floor", http.MethodPost, "/v1/operator/gpu-prices", operator,
			map[string]any{"gpu_type": "H100", "micros_per_gpu_hour": 2_000_000, "cost_micros_per_gpu_hour": 1_500_000}, http.StatusBadRequest},
		{"unknown field", http.MethodPost, "/v1/operator/gpu-prices", operator, map[string]any{"gpu": "H100"}, http.StatusBadRequest},
		{"list", http.MethodGet, "/v1/operator/gpu-prices", operator, nil, http.StatusOK},
		{"member cannot start charging", http.MethodPut, "/v1/operator/orgs/" + org.ID + "/compute-billing", owner, map[string]any{"from": later}, http.StatusUnauthorized},
		{"start in the past", http.MethodPut, "/v1/operator/orgs/" + org.ID + "/compute-billing", operator,
			map[string]any{"from": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}, http.StatusBadRequest},
		{"start after notice", http.MethodPut, "/v1/operator/orgs/" + org.ID + "/compute-billing", operator, map[string]any{"from": later}, http.StatusOK},
		{"stop", http.MethodPut, "/v1/operator/orgs/" + org.ID + "/compute-billing", operator, map[string]any{"from": nil}, http.StatusOK},
		{"unknown org", http.MethodPut, "/v1/operator/orgs/org_missing/compute-billing", operator, map[string]any{"from": nil}, http.StatusNotFound},
	}
	for _, c := range cases {
		code, body := call(c.method, c.path, c.token, c.body)
		if code != c.want {
			t.Fatalf("%s: %d %s, want %d", c.name, code, body, c.want)
		}
		if c.name == "list" && !strings.Contains(body, `"micros_per_gpu_hour":3000000`) {
			t.Fatalf("list: %s", body)
		}
	}
}
