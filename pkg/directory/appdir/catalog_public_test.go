package appdir

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/modelapi"
)

const seedJSON = `{"models":[
 {"id":"kokoro","name":"Kokoro","category":"speech","status":"live","tagline":"t","provider":"Hexgrad",
  "price":{"unit":"1M characters","micros_per_unit":15000000},"sample_rate_hz":24000,"max_input_characters":5000,
  "voices":[{"id":"af","name":"Af"}],"languages":["en"],"upstream":"http://engine.internal:8000/"},
 {"id":"omni","name":"Omni","category":"speech_to_speech","status":"preview","tagline":"t","provider":"Qwen"}]}`

func TestPgCatalogSeed(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	seed, err := modelapi.ParseCatalogSeed(strings.NewReader(seedJSON))
	if err != nil {
		t.Fatal(err)
	}
	seeded, differs, err := f.SeedCatalog(ctx, seed)
	if err != nil || !seeded || differs {
		t.Fatalf("first seed: %v %v %v", seeded, differs, err)
	}
	got, err := f.CatalogLegacyModels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := modelapi.ParseCatalogSeed(strings.NewReader(seedJSON))
	if gj, _ := json.Marshal(got.Models()); string(gj) != func() string { b, _ := json.Marshal(want.Models()); return string(b) }() {
		t.Fatalf("round trip:\n%s", gj)
	}
	k, ok := got.Model("kokoro")
	if !ok || !k.Invocable() || k.Upstream != "http://engine.internal:8000" {
		t.Fatalf("TTS entry changed: %+v", k)
	}
	if o, _ := got.Model("omni"); o.Status != "coming_soon" {
		t.Fatalf("preview not folded: %q", o.Status)
	}
	// Seeding again changes nothing; a different file is reported, never applied.
	if seeded, differs, err := f.SeedCatalog(ctx, seed); err != nil || seeded || differs {
		t.Fatalf("second seed: %v %v %v", seeded, differs, err)
	}
	other, _ := modelapi.ParseCatalogSeed(strings.NewReader(strings.Replace(seedJSON, `"Kokoro"`, `"Kokoro 2"`, 1)))
	if seeded, differs, err := f.SeedCatalog(ctx, other); err != nil || seeded || !differs {
		t.Fatalf("changed file: %v %v %v", seeded, differs, err)
	}
	// Legacy entries never appear among realtime models.
	if list, err := f.CatalogPublicModels(ctx); err != nil || len(list) != 0 {
		t.Fatalf("realtime list: %+v %v", list, err)
	}
}

func TestPgCatalogPublicReads(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	f.reviewedGPUCost(t, "H100", 3_000_000)
	f.servingModel(t, "qwen/qwen3-omni", "2026-12-17", "apache-2.0", "catalog-qwen-omni-20261217", false)
	if err := f.PutCatalogModel(ctx, CatalogOperator, "nvidia/soon", CatalogModelInput{DisplayName: "Soon", Category: "speech_to_speech"}); err != nil {
		t.Fatal(err)
	}
	list, err := f.CatalogPublicModels(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("list: %+v %v", list, err)
	}
	soon, omni := list[0], list[1]
	if soon.ID != "nvidia/soon" || soon.Status != "coming_soon" || soon.Revision != "" || soon.Price != nil {
		t.Fatalf("coming soon: %+v", soon)
	}
	if omni.Status != "live" || omni.Revision != "2026-12-17" || omni.ServingTier != "preview" || omni.LicenseClass != "commercial" ||
		omni.Price == nil || omni.Price.Unit != "minute" || omni.Price.MicrosPerUnit != 20_000 || omni.Endpoint != "/v1/realtime" {
		t.Fatalf("omni: %+v", omni)
	}
	raw, _ := json.Marshal(list)
	for _, secret := range []string{"catalog-qwen", testImage, "sha256:aaaa"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("listing leaks %q: %s", secret, raw)
		}
	}
	d, err := f.CatalogPublicModel(ctx, mustRef(t, "qwen/qwen3-omni@2026-12-17"))
	if err != nil || d.Revision != "2026-12-17" || len(d.Revisions) != 1 || len(d.AliasHistory) != 1 ||
		d.Licence == nil || d.Licence.ID != "apache-2.0" || d.Conformance == nil || d.Benchmark == nil || d.Benchmark.SHA256 != testReportSHA {
		t.Fatalf("detail: %+v %v", d, err)
	}
	raw, _ = json.Marshal(d)
	if strings.Contains(string(raw), "catalog-qwen") || strings.Contains(string(raw), testImage) {
		t.Fatalf("detail leaks the app or digest: %s", raw)
	}
	for _, ref := range []string{"qwen/qwen3-omni@2026-12-18", "qwen/none"} {
		if _, err := f.CatalogPublicModel(ctx, mustRef(t, ref)); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s: %v", ref, err)
		}
	}
}
