package appapi

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/time/rate"

	"github.com/semaphoreinf/platform/pkg/modelapi"
	"github.com/semaphoreinf/platform/pkg/modelintake"
	"github.com/semaphoreinf/platform/pkg/modelintake/intaketest"
)

// Plan 39 R6: the Hugging Face watcher writes release records, intake readings and licence
// proposals through the operator API, idempotently, and an operator confirms a proposal.
func TestPgCatalogIntakeThroughTheOperatorAPI(t *testing.T) {
	store, dsn := pilotTestStoreWithDSN(t)
	ctx := t.Context()
	if err := store.Migrate(ctx, allAppMigrations(t)...); err != nil {
		t.Fatal(err)
	}
	const operator = "operator-token-for-catalog-intake-test"
	api, err := New(store, operator, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalOrganizations(bytes.Repeat([]byte{9}, 32)); err != nil {
		t.Fatal(err)
	}
	legacy, err := modelapi.ParseCatalogSeed(bytes.NewReader([]byte(`{"models":[{"id":"world","name":"World","category":"world_model","status":"preview","tagline":"t","provider":"Semafore"}]}`)))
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

	if _, err := modelintake.NewOperatorAPI(server.URL, "", nil); err == nil {
		t.Fatal("empty token accepted")
	}
	bad, _ := modelintake.NewOperatorAPI(server.URL, "wrong", server.Client())
	if _, _, err := bad.Cursor(ctx, "hf-watcher", "pipeline:audio-to-audio"); err == nil {
		t.Fatal("wrong token accepted")
	}
	op, err := modelintake.NewOperatorAPI(server.URL, operator, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	fx := intaketest.New(t, "../modelintake/testdata")
	inf := rate.NewLimiter(rate.Inf, 1)
	clients := modelintake.Clients{
		HF: modelintake.NewHF("", fx.Client(), inf), GitHub: modelintake.NewGitHub("", fx.Client(), inf, ""),
		Pages: modelintake.NewPages(fx.Client(), inf),
		Now:   func() time.Time { return time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC) },
	}
	w := &modelintake.Watcher{Clients: clients, Store: op, Families: modelintake.StaticFamilies(modelintake.DefaultFamilies()),
		Config: modelintake.Config{Repos: []string{
			"Qwen/Qwen3-Omni-30B-A3B-Instruct", "openbmb/MiniCPM-o-4_5", "higurashi-ai/Haru-4B", "nvidia/personaplex-7b-v1"}}}
	first, err := w.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"commercial", "commercial", "needs_review", "commercial_conditions"}
	for i, r := range first {
		if r.Action != "created" || r.Proposal == nil || r.Proposal.Class != want[i] || r.Class != "needs_review" || r.Recorded == "" {
			t.Fatalf("%s: %+v", r.Repo, r)
		}
	}
	second, err := w.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range second {
		if r.Action != "updated" || r.ReleaseID != first[i].ReleaseID || r.Recorded != first[i].Recorded {
			t.Fatalf("rerun %s: %+v", r.Repo, r)
		}
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	for table, want := range map[string]int{"catalog_releases": 4, "catalog_licence_proposals": 4, "catalog_release_popularity": 4, "catalog_release_intake": 4} {
		var n int
		if err := conn.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil || n != want {
			t.Fatalf("%s rows = %d, %v", table, n, err)
		}
	}

	// The operator confirms Qwen3-Omni's proposal: the release becomes commercial, reviewed.
	if _, err := op.Decide(ctx, first[0].Recorded, true, "", "", "no reviewer"); err == nil {
		t.Fatal("decision without a reviewer accepted")
	}
	got, err := op.Decide(ctx, first[0].Recorded, true, "", "operator", "GitHub QwenLM/Qwen3-Omni LICENSE Apache-2.0 at a pinned commit")
	if err != nil || got["state"] != "confirmed" || got["applied"] != true {
		t.Fatalf("decide = %v, %v", got, err)
	}
	m, err := op.FindRelease(ctx, "Qwen/Qwen3-Omni-30B-A3B-Instruct", first[0].Revision, "")
	if err != nil || m.Release.LicenceClass != "commercial" {
		t.Fatalf("release = %+v, %v", m, err)
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/v1/operator/catalog/releases/"+first[3].ReleaseID+"/licence-proposals", nil)
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("proposals without the admin token = %d", resp.StatusCode)
	}
}
