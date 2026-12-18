package appapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/modelapi"
)

// Plan 39 R4, ADR-152 §5 (2026-12-17): the licence operator API over HTTP — a record without a
// Hugging Face LICENSE file, a family reviewed once and applied, and an agreement.
func TestPgModelCatalogLicenceRoutes(t *testing.T) {
	store, _ := pilotTestStoreWithDSN(t)
	ctx := t.Context()
	if err := store.Migrate(ctx, allAppMigrations(t)...); err != nil {
		t.Fatal(err)
	}
	const operator = "operator-token-for-the-catalog-licence-test"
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
	if err := api.EnableModelAPIs(ModelAPIs{Catalog: legacy}); err != nil {
		t.Fatal(err)
	}
	if err := api.EnableModelCatalog(nil); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.Handler())
	defer server.Close()
	approval := "" // the X-Sema-Licence-Approval header calls send
	call := func(method, path, token string, body any) (int, map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequestWithContext(ctx, method, server.URL+path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+token)
		if approval != "" {
			req.Header.Set(licenceApprovalHeader, approval)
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
		data, _ := out["data"].(map[string]any)
		return data
	}
	if got, _ := call("GET", "/v1/operator/catalog/licence-families", "not-the-operator", nil); got != http.StatusUnauthorized {
		t.Fatalf("families without the operator token: %d", got)
	}
	release := func(repo, licence string) string {
		t.Helper()
		rel := must(http.StatusCreated, "POST", "/v1/operator/catalog/releases", map[string]any{
			"source": "huggingface", "repo": repo, "revision": strings.Repeat("cd", 20),
			"licence_id": licence, "modality": "speech_to_speech"})
		return rel["id"].(string)
	}
	if got, _ := call("POST", "/v1/operator/catalog/releases", operator, map[string]any{"licence_family": "cc-by-4.0"}); got != http.StatusBadRequest {
		t.Fatalf("a caller set the licence family: %d", got)
	}
	evidence := func(licence string) map[string]any {
		return map[string]any{"declared_tag": licence, "text_source": map[string]any{"kind": "github",
			"url":        "https://github.com/lab/model/blob/" + strings.Repeat("e", 40) + "/LICENSE",
			"pinned_ref": strings.Repeat("e", 40), "sha256": strings.Repeat("f", 64)}, "decided_by": "catalog agent"}
	}
	// MiniCPM-o: no Hugging Face LICENSE file, Apache-2.0 on GitHub.
	minicpm := release("openbmb/MiniCPM-o-4_5", "apache-2.0")
	if rec := must(http.StatusCreated, "POST", "/v1/operator/catalog/releases/"+minicpm+"/licence-records", evidence("apache-2.0")); rec["class"] != "commercial" {
		t.Fatalf("record: %v", rec)
	}
	bad := evidence("apache-2.0")
	bad["text_source"].(map[string]any)["pinned_ref"] = "main"
	if got, _ := call("POST", "/v1/operator/catalog/releases/"+minicpm+"/licence-records", operator, bad); got != http.StatusBadRequest {
		t.Fatalf("unpinned source: %d", got)
	}
	records := must(http.StatusOK, "GET", "/v1/operator/catalog/releases/"+minicpm+"/licence-records", nil)["records"].([]any)
	if len(records) != 2 {
		t.Fatalf("records: %v", records)
	}
	// R6's intake proposes; an operator confirms or rejects.
	qwen := release("Qwen/Qwen3-Omni-30B-A3B-Instruct", "other")
	proposal := evidence("apache-2.0")
	delete(proposal, "decided_by")
	proposal["proposed_by"], proposal["proposed_class"], proposal["narrowing"] = "r6-intake", "commercial", []string{}
	proposal["base_model"], proposal["base_licence"], proposal["family"] = "", "", ""
	p := must(http.StatusCreated, "POST", "/v1/operator/catalog/releases/"+qwen+"/licence-proposals", proposal)
	if p["status"] != "proposed" {
		t.Fatalf("proposal: %v", p)
	}
	pending := must(http.StatusOK, "GET", "/v1/operator/catalog/licence-proposals", nil)["proposals"].([]any)
	if len(pending) != 1 {
		t.Fatalf("pending: %v", pending)
	}
	id := strconv.FormatFloat(p["id"].(float64), 'f', 0, 64)
	if got, _ := call("POST", "/v1/operator/catalog/licence-proposals/abc/confirm", operator, map[string]any{"decided_by": "user"}); got != http.StatusBadRequest {
		t.Fatalf("bad proposal id: %d", got)
	}
	if c := must(http.StatusCreated, "POST", "/v1/operator/catalog/licence-proposals/"+id+"/confirm", map[string]any{"decided_by": "user"}); c["class"] != "commercial" {
		t.Fatalf("confirm: %v", c)
	}
	if got, _ := call("POST", "/v1/operator/catalog/licence-proposals/"+id+"/reject", operator, map[string]any{"decided_by": "user", "note": "late"}); got != http.StatusConflict {
		t.Fatalf("rejected after confirming: %d", got)
	}
	// Moshi under CC-BY-4.0: the family is a draft until the user's review.
	moshi := release("kyutai/moshiko-pytorch-bf16", "cc-by-4.0")
	must(http.StatusCreated, "POST", "/v1/operator/catalog/releases/"+moshi+"/licence-records", evidence("cc-by-4.0"))
	if rec := must(http.StatusCreated, "POST", "/v1/operator/catalog/releases/"+moshi+"/licence-family",
		map[string]any{"family": "cc-by-4.0", "decided_by": "catalog agent"}); rec["class"] != "needs_review" {
		t.Fatalf("draft family applied: %v", rec)
	}
	if got, _ := call("PUT", "/v1/operator/catalog/licence-families/cc-by-4.0", operator, map[string]any{"approved_by": "me"}); got != http.StatusBadRequest {
		t.Fatalf("approval through PUT: %d", got)
	}
	must(http.StatusOK, "PUT", "/v1/operator/catalog/licence-families/cc-by-4.0", map[string]any{
		"display_name": "Creative Commons Attribution 4.0", "licence_ids": []string{"cc-by-4.0"},
		"attribution_text": "Moshi by Kyutai, licensed under CC-BY-4.0", "restrictions": []string{}, "caps": []string{}})
	// Approving needs the user's licence approval token besides the operator token; with none
	// configured approval is unavailable, and nothing falls back to the operator token.
	approve := map[string]any{"approved_by": "user", "note": "one-time review"}
	const approvePath = "/v1/operator/catalog/licence-families/cc-by-4.0/approve"
	for _, header := range []string{"", operator, "some-licence-approval-token-of-enough-length"} {
		approval = header
		if got, out := call("POST", approvePath, operator, approve); got != http.StatusForbidden ||
			!strings.Contains(fmt.Sprint(out["error"]), "SEMA_LICENCE_APPROVAL_TOKEN is not set") {
			t.Fatalf("approval with no token configured (header %q): %d %v", header, got, out)
		}
	}
	if api.SetLicenceApprovalToken("short") == nil || api.SetLicenceApprovalToken(operator) == nil {
		t.Fatal("a short approval token, or the operator token, was accepted")
	}
	const approvalToken = "the-users-own-licence-approval-token-0123"
	if err := api.SetLicenceApprovalToken(approvalToken); err != nil {
		t.Fatal(err)
	}
	for _, header := range []string{"", operator, approvalToken + "x"} {
		approval = header
		if got, out := call("POST", approvePath, operator, approve); got != http.StatusForbidden {
			t.Fatalf("approval with header %q: %d %v", header, got, out)
		}
	}
	approval = approvalToken
	if got, _ := call("POST", approvePath, "", approve); got != http.StatusUnauthorized {
		t.Fatalf("approval token without the operator token: %d", got)
	}
	if fam := must(http.StatusOK, "POST", approvePath, approve); fam["approved_by"] != "user" || fam["approved_with_token"] != true {
		t.Fatalf("approve: %v", fam)
	}
	if got, _ := call("POST", approvePath, operator, approve); got != http.StatusConflict {
		t.Fatalf("approved twice: %d", got)
	}
	approval = "" // applying an approved family needs only the operator token
	if rec := must(http.StatusCreated, "POST", "/v1/operator/catalog/releases/"+moshi+"/licence-family",
		map[string]any{"family": "cc-by-4.0", "decided_by": "catalog agent"}); rec["class"] != "commercial_conditions" {
		t.Fatalf("approved family applied: %v", rec)
	}
	families := must(http.StatusOK, "GET", "/v1/operator/catalog/licence-families", nil)["families"].([]any)
	if len(families) < 2 {
		t.Fatalf("families: %v", families)
	}
	// Fish: needs_agreement until the signed agreement is recorded.
	fish := release("fishaudio/realtime1-mini-thinker", "other")
	if rel := must(http.StatusOK, "GET", "/v1/operator/catalog/releases/"+fish, nil); rel["licence_class"] != "needs_agreement" {
		t.Fatalf("fish: %v", rel)
	}
	if got, _ := call("POST", "/v1/operator/catalog/releases/"+fish+"/agreements", operator, map[string]any{"kind": "hosting"}); got != http.StatusBadRequest {
		t.Fatalf("incomplete agreement: %d", got)
	}
	agreement := map[string]any{
		"kind": "hosting", "counterparty": "Fish Audio", "signed_on": "2026-12-17", "scope": "hosted API",
		"document_ref": "contracts/fish.pdf", "recorded_by": "user"}
	if got, _ := call("POST", "/v1/operator/catalog/releases/"+fish+"/agreements", operator, agreement); got != http.StatusForbidden {
		t.Fatalf("agreement without the approval token: %d", got)
	}
	approval = approvalToken
	a := must(http.StatusCreated, "POST", "/v1/operator/catalog/releases/"+fish+"/agreements", agreement)
	if a["id"] == nil {
		t.Fatalf("agreement: %v", a)
	}
	if got, _ := call("POST", "/v1/operator/catalog/releases/rel_nope0000/agreements", operator, map[string]any{
		"kind": "hosting", "counterparty": "x", "signed_on": "2026-12-17", "scope": "x", "document_ref": "x", "recorded_by": "x"}); got != http.StatusNotFound {
		t.Fatalf("unknown release: %d", got)
	}
}
