package appapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/modelapi"
)

const catalogTestSHA = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"

// Plan 39 R4: the operator builds a catalog model end to end over HTTP, and the public routes
// list it beside today's TTS entries without leaking the app or digest.
func TestPgModelCatalogOperatorAndPublicRoutes(t *testing.T) {
	store, _ := pilotTestStoreWithDSN(t)
	ctx := t.Context()
	if err := store.Migrate(ctx, allAppMigrations(t)...); err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.IssueLocalIdentity(ctx, "r4-owner", "r4-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "semafore-catalog")
	if err != nil {
		t.Fatal(err)
	}
	const operator = "operator-token-for-model-catalog-test"
	api, err := New(store, operator, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalOrganizations(bytes.Repeat([]byte{9}, 32)); err != nil {
		t.Fatal(err)
	}
	legacy, err := modelapi.ParseCatalogSeed(strings.NewReader(`{"models":[
 {"id":"world","name":"World","category":"world_model","status":"preview","tagline":"t","provider":"Semafore"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableModelCatalog(nil); err == nil {
		t.Fatal("the catalog enabled without Model APIs")
	}
	if err := api.EnableModelAPIs(ModelAPIs{Catalog: legacy}); err != nil {
		t.Fatal(err)
	}
	if err := api.EnableModelCatalog(nil); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.Handler())
	defer server.Close()
	call := func(method, path, token string, body any) (int, map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequestWithContext(ctx, method, server.URL+path, bytes.NewReader(raw))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	must := func(want int, method, path string, body any) map[string]any {
		t.Helper()
		got, out := call(method, path, operator, body)
		if got != want {
			t.Fatalf("%s %s = %d, want %d: %v", method, path, got, want, out)
		}
		return out
	}
	if got, _ := call("PUT", "/v1/operator/catalog/org", owner, map[string]string{"org": org.ID}); got != http.StatusUnauthorized {
		t.Fatalf("a member token set the catalog org: %d", got)
	}
	must(http.StatusOK, "PUT", "/v1/operator/catalog/org", map[string]string{"org": org.ID})
	if got, _ := call("POST", "/v1/operator/catalog/releases", operator, map[string]any{"licence_class": "commercial"}); got != http.StatusBadRequest {
		t.Fatalf("a caller set the licence class: %d", got)
	}
	rel := must(http.StatusCreated, "POST", "/v1/operator/catalog/releases", map[string]any{
		"source": "huggingface", "repo": "Qwen/Qwen3-Omni", "revision": strings.Repeat("ab", 20),
		"licence_id": "apache-2.0", "licence_file_id": "apache-2.0", "modality": "speech_to_speech"})["data"].(map[string]any)
	if rel["licence_class"] != "commercial" {
		t.Fatalf("release: %v", rel)
	}
	const model = "/v1/operator/catalog/models/qwen/qwen3-omni"
	must(http.StatusOK, "PUT", model, map[string]any{"display_name": "Qwen3-Omni", "category": "speech_to_speech", "tagline": "Omni"})
	const app = "catalog-qwen-qwen3-omni-20261217"
	must(http.StatusCreated, "POST", model+"/revisions", map[string]any{
		"revision": "2026-12-17", "release_id": rel["id"], "engine_name": "vllm-omni", "engine_version": "0.11.0",
		"engine_image_digest": "sha256:" + catalogTestSHA, "protocol_version": "2026-12-17", "app": app, "serving_tier": "preview",
		"capabilities": map[string]any{"mode": "turn", "voices": []string{"Chelsie"}},
		"conformance":  map[string]any{"path": "c.json", "sha256": catalogTestSHA}, "conformance_passed": true,
		"benchmark": map[string]any{"path": "b.json", "sha256": catalogTestSHA}, "gpu_type": "H100", "gpus_per_replica": 1, "sessions_per_replica": 10,
	})
	must(http.StatusConflict, "POST", "/v1/operator/catalog/prices", map[string]any{"model": "qwen/qwen3-omni", "revision": "2026-12-17"})
	must(http.StatusCreated, "POST", "/v1/operator/gpu-prices", map[string]any{"gpu_type": "H100", "micros_per_gpu_hour": 6_000_000,
		"cost_micros_per_gpu_hour": 3_000_000, "effective_from": time.Now().UTC().Format(time.RFC3339Nano)})
	price := must(http.StatusCreated, "POST", "/v1/operator/catalog/prices", map[string]any{"model": "qwen/qwen3-omni", "revision": "2026-12-17"})["data"].(map[string]any)
	if price["micros_per_minute"] != float64(20_000) {
		t.Fatalf("price: %v", price)
	}
	must(http.StatusConflict, "POST", model+"/revisions/2026-12-17/publish", nil)
	// The catalog org's operator deploys the revision's app as any organization app: a full
	// realtime spec through the org apps route, which the gateway can admit.
	raw, err := os.ReadFile("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := appspec.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	spec.Name, spec.Path = app, "/v1/realtime"
	spec.Session.RealtimeAdapter, spec.Session.IdleTimeoutS, spec.Session.MaxDurationS = "2026-12-17", 120, 3600
	if got, out := call("PUT", "/v1/orgs/"+org.ID+"/apps/"+app, owner, map[string]any{"spec": spec}); got != http.StatusOK {
		t.Fatalf("deploy %s: %d %v", app, got, out)
	}
	must(http.StatusOK, "POST", model+"/revisions/2026-12-17/publish", nil)
	must(http.StatusBadRequest, "POST", model+"/alias", map[string]any{"revision": "2026-12-17"})
	must(http.StatusOK, "POST", model+"/alias", map[string]any{"revision": "2026-12-17", "reason": "first preview"})
	must(http.StatusOK, "PUT", model, map[string]any{"display_name": "Qwen3-Omni", "category": "speech_to_speech", "tagline": "Omni", "status": "live"})
	must(http.StatusBadRequest, "POST", model+"/revisions/2026-12-17/deprecate", map[string]any{"retires_at": time.Now().Add(time.Hour)})
	must(http.StatusOK, "POST", "/v1/operator/catalog/loss-cap/sweep", nil)
	must(http.StatusOK, "PUT", model+"/revisions/2026-12-17/samples", map[string]any{
		"samples": []map[string]any{{"url": "https://cdn.example/omni/1.opus", "label": "Booking a table"}}})
	must(http.StatusBadRequest, "PUT", model+"/revisions/2026-12-17/samples", map[string]any{
		"samples": []map[string]any{{"url": "file:///etc/passwd", "label": "x"}}})
	seeded := must(http.StatusOK, "POST", "/v1/operator/catalog/test-models/seed", nil)["data"].(map[string]any)
	if fakes, _ := seeded["test_models"].([]any); len(fakes) != 3 || fakes[0].(map[string]any)["state"] != "pending" {
		t.Fatalf("test models without apps: %v", seeded)
	}

	got, list := call("GET", "/v1/models", "", nil)
	data, _ := list["data"].([]any)
	if got != http.StatusOK || len(data) != 2 {
		t.Fatalf("listing: %d %v", got, list)
	}
	if world := data[0].(map[string]any); world["id"] != "world" || world["status"] != "coming_soon" {
		t.Fatalf("legacy entry: %v", world)
	}
	omni := data[1].(map[string]any)
	if omni["id"] != "qwen/qwen3-omni" || omni["serving_tier"] != "preview" || omni["license_class"] != "commercial" ||
		omni["revision"] != "2026-12-17" || omni["endpoint"] != "/v1/realtime" || omni["start_on_request"] != false ||
		omni["replica_state"] != "cold" || omni["playground_allowed"] != false || omni["test_mode"] != false ||
		omni["licence_badge"] != "Commercial" || !strings.HasPrefix(omni["status_line"].(string), "Preview · stock engine") ||
		len(omni["samples"].([]any)) != 1 {
		t.Fatalf("realtime entry: %v", omni)
	}
	got, detail := call("GET", "/v1/models/qwen/qwen3-omni@2026-12-17", "", nil)
	raw, _ = json.Marshal(detail)
	if got != http.StatusOK || strings.Contains(string(raw), app) || strings.Contains(string(raw), "sha256:"+catalogTestSHA) {
		t.Fatalf("detail: %d %s", got, raw)
	}
	if got, _ := call("GET", "/v1/models/qwen/qwen3-omni@2026-12-18", "", nil); got != http.StatusNotFound {
		t.Fatalf("unknown revision: %d", got)
	}
	if got, _ := call("GET", "/v1/models/Qwen/omni", "", nil); got != http.StatusBadRequest {
		t.Fatalf("bad ref: %d", got)
	}
	// A customer org cannot take a catalog- app name once the catalog org is set.
	other, err := store.CreateOrganization(ctx, owner, "customer")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Deploy(ctx, other.ID, "catalog-steal", json.RawMessage(`{}`), "d", nil); err == nil {
		t.Fatal("a customer took a catalog- app name")
	}
}
