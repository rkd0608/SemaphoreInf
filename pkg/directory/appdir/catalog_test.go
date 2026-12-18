package appdir

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/modelapi"
)

const (
	catalogMigrations = "../../../infra/migrations/"
	testCommit        = "0123456789abcdef0123456789abcdef01234567"
	testImage         = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testReportSHA     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type catalogFixture struct {
	*costFixture
}

// newCatalogFixture makes the cost fixture's organization the Semafore (catalog) org.
func newCatalogFixture(t *testing.T) *catalogFixture {
	t.Helper()
	ctx := t.Context()
	cf := newCostFixture(t, ctx)
	if err := cf.Migrate(ctx, catalogMigrations+"0096_model_api_credit.sql", catalogMigrations+"0107_compute_billing.sql",
		catalogMigrations+"0110_model_catalog.sql", catalogMigrations+"0111_catalog_prices.sql",
		catalogMigrations+"0112_catalog_loss_cap.sql", catalogMigrations+"0115_catalog_licence_classes.sql"); err != nil {
		t.Fatal(err)
	}
	if err := cf.SetCatalogOwnerOrg(ctx, CatalogOperator, cf.org); err != nil {
		t.Fatal(err)
	}
	return &catalogFixture{costFixture: cf}
}

// deployCatalogApp registers app in the catalog org, as a real deploy would.
// deployCatalogApp deploys app as production does: an organization app of the catalog org with
// a full realtime spec (ADR-064), so the gateway can admit it.
func (f *catalogFixture) deployCatalogApp(t *testing.T, app string) {
	t.Helper()
	f.deployCatalogAppSpec(t, app, `{"session":{"realtime_adapter":"2026-12-17","idle_timeout_s":120,"max_duration_s":3600}}`)
}

func (f *catalogFixture) release(t *testing.T, licence, file string) CatalogRelease {
	t.Helper()
	r, err := f.CreateCatalogRelease(t.Context(), "hf-watcher", CatalogRelease{
		Source: "huggingface", Repo: "Qwen/Qwen3-Omni", Revision: strconv.FormatInt(time.Now().UnixNano(), 16) + testCommit[:24],
		LicenceID: licence, LicenceFileID: file, Modality: "speech_to_speech",
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func revisionInput(release, rev, app string, passed bool) CatalogRevisionInput {
	gpus, sessions := 1, 10
	return CatalogRevisionInput{
		Revision: rev, ReleaseID: release, EngineName: "vllm-omni", EngineVersion: "0.11.0", EngineImageDigest: testImage,
		ProtocolVersion: "2026-12-17", App: app, ServingTier: modelapi.TierPreview,
		Capabilities:      json.RawMessage(`{"protocol_version":"2026-12-17","mode":"turn"}`),
		Conformance:       CatalogEvidence{Path: "reports/conformance.json", SHA256: testReportSHA, Data: json.RawMessage(`[{"feature":"barge_in","pass":true}]`)},
		ConformancePassed: passed,
		Benchmark:         CatalogEvidence{Path: "reports/capacity.json", SHA256: testReportSHA, Data: json.RawMessage(`{"first_audio_p95_ms":420}`)},
		GPUType:           "H100", GPUsPerReplica: &gpus, SessionsPerReplica: &sessions,
	}
}

func TestPgCatalogReleaseLicenceClassAtIntake(t *testing.T) {
	f := newCatalogFixture(t)
	cases := []struct{ licence, file, want string }{
		{"apache-2.0", "apache-2.0", modelapi.LicenceCommercial},
		{"apache-2.0", "", modelapi.LicenceNeedsReview},
		{"nvidia-open-model-license", "nvidia-open-model-license", modelapi.LicenceNeedsReview},
		{"cc-by-nc-4.0", "cc-by-nc-4.0", modelapi.LicenceNonCommercial},
	}
	for _, c := range cases {
		if r := f.release(t, c.licence, c.file); r.LicenceClass != c.want || !strings.HasPrefix(r.ID, "rel_") || r.State != "new" {
			t.Errorf("%s/%s: %+v", c.licence, c.file, r)
		}
	}
	// A gated repo needs review even under a permissive licence.
	r, err := f.CreateCatalogRelease(t.Context(), "op", CatalogRelease{Source: "huggingface", Repo: "x/y", Revision: testCommit,
		LicenceID: "mit", LicenceFileID: "mit", Gated: true, Modality: "speech"})
	if err != nil || r.LicenceClass != modelapi.LicenceNeedsReview {
		t.Fatalf("gated: %+v %v", r, err)
	}
	// A Hugging Face release must pin a full commit SHA.
	if _, err := f.CreateCatalogRelease(t.Context(), "op", CatalogRelease{Source: "huggingface", Repo: "x/y", Revision: "main",
		LicenceID: "mit", Modality: "speech"}); !errors.Is(err, ErrCatalogInvalid) {
		t.Fatalf("branch name accepted: %v", err)
	}
}

func TestPgCatalogLifecycle(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	const model = "qwen/qwen3-omni"
	rel := f.release(t, "apache-2.0", "apache-2.0")
	if err := f.PutCatalogModel(ctx, CatalogOperator, model, CatalogModelInput{DisplayName: "Qwen3-Omni", Category: "speech_to_speech", Status: "live"}); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("live without alias: %v", err)
	}
	if err := f.PutCatalogModel(ctx, CatalogOperator, model, CatalogModelInput{DisplayName: "Qwen3-Omni", Category: "speech_to_speech"}); err != nil {
		t.Fatal(err)
	}
	const day1, day2 = "2026-12-17", "2026-12-18"
	app1, app2 := "catalog-qwen-qwen3-omni-20261217", "catalog-qwen-qwen3-omni-20261218"
	if _, err := f.AddCatalogRevision(ctx, CatalogOperator, model, revisionInput(rel.ID, day1, app1, false)); err != nil {
		t.Fatal(err)
	}
	// Publishing needs green conformance, a deployed app and (for an API model) a price.
	if _, err := f.PublishCatalogRevision(ctx, CatalogOperator, model, day1); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("red conformance published: %v", err)
	}
	if _, err := f.AddCatalogRevision(ctx, CatalogOperator, model, revisionInput(rel.ID, day1, app1, true)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.PublishCatalogRevision(ctx, CatalogOperator, model, day1); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("undeployed app published: %v", err)
	}
	f.deployCatalogApp(t, app1)
	if _, err := f.PublishCatalogRevision(ctx, CatalogOperator, model, day1); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("unpriced API model published: %v", err)
	}
	f.reviewedGPUCost(t, "H100", 3_000_000)
	if _, err := f.AddCatalogPrice(ctx, CatalogOperator, model, day1, CatalogPriceInput{}); err != nil {
		t.Fatal(err)
	}
	rev, err := f.PublishCatalogRevision(ctx, CatalogOperator, model, day1)
	if err != nil || rev.State != "serving" || rev.PublishedAt == nil {
		t.Fatalf("publish: %+v %v", rev, err)
	}
	// A serving revision is immutable: re-registering it is refused.
	if _, err := f.AddCatalogRevision(ctx, CatalogOperator, model, revisionInput(rel.ID, day1, app1, true)); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("serving revision replaced: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE catalog_revisions SET engine_version='x' WHERE model_id=$1`, model); err == nil {
		t.Fatal("the schema let a serving revision change")
	}
	if err := f.MoveCatalogAlias(ctx, CatalogOperator, model, day1, ""); !errors.Is(err, ErrCatalogInvalid) {
		t.Fatalf("alias without reason: %v", err)
	}
	if err := f.MoveCatalogAlias(ctx, CatalogOperator, model, day1, "first preview"); err != nil {
		t.Fatal(err)
	}
	if err := f.PutCatalogModel(ctx, CatalogOperator, model, CatalogModelInput{DisplayName: "Qwen3-Omni", Category: "speech_to_speech", Status: "live"}); err != nil {
		t.Fatal(err)
	}
	var tier, class string
	if err := f.pool.QueryRow(ctx, `SELECT serving_tier, licence_class FROM catalog_models WHERE model_id=$1`, model).Scan(&tier, &class); err != nil || tier != "preview" || class != "commercial" {
		t.Fatalf("derived columns: %s %s %v", tier, class, err)
	}
	// A second revision, then the alias moves and the first is deprecated with 90 days' notice.
	if _, err := f.AddCatalogRevision(ctx, CatalogOperator, model, revisionInput(rel.ID, day2, app2, true)); err != nil {
		t.Fatal(err)
	}
	f.deployCatalogApp(t, app2)
	if _, err := f.AddCatalogPrice(ctx, CatalogOperator, model, day2, CatalogPriceInput{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.PublishCatalogRevision(ctx, CatalogOperator, model, day2); err != nil {
		t.Fatal(err)
	}
	soon := time.Now().Add(30 * 24 * time.Hour)
	later := time.Now().Add(91 * 24 * time.Hour)
	if err := f.DeprecateCatalogRevision(ctx, CatalogOperator, model, day1, later, day2); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("deprecated the alias target: %v", err)
	}
	if err := f.MoveCatalogAlias(ctx, CatalogOperator, model, day2, "newer engine"); err != nil {
		t.Fatal(err)
	}
	if err := f.DeprecateCatalogRevision(ctx, CatalogOperator, model, day1, soon, day2); !errors.Is(err, ErrCatalogInvalid) {
		t.Fatalf("30 days' notice accepted: %v", err)
	}
	if err := f.DeprecateCatalogRevision(ctx, CatalogOperator, model, day1, later, day2); err != nil {
		t.Fatal(err)
	}
	if err := f.MoveCatalogAlias(ctx, CatalogOperator, model, day1, "back"); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("alias moved to a deprecated revision: %v", err)
	}
	var moves int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM catalog_alias_history WHERE model_id=$1`, model).Scan(&moves); err != nil || moves != 2 {
		t.Fatalf("alias history: %d %v", moves, err)
	}
	if _, err := f.pool.Exec(ctx, `DELETE FROM catalog_alias_history`); err == nil {
		t.Fatal("alias history is not append-only")
	}
	// Retirement happens when retires_at passes.
	if _, err := f.pool.Exec(ctx, `ALTER TABLE catalog_revisions DISABLE TRIGGER catalog_revision_guard`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE catalog_revisions SET retires_at=clock_timestamp() - interval '1 second' WHERE model_id=$1 AND revision_id=$2::date`, model, day1); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `ALTER TABLE catalog_revisions ENABLE TRIGGER catalog_revision_guard`); err != nil {
		t.Fatal(err)
	}
	if n, err := f.RetireDueCatalogRevisions(ctx); err != nil || n != 1 {
		t.Fatalf("retire: %d %v", n, err)
	}
	// Withdrawal of a preview needs 30 days' notice.
	if err := f.WithdrawCatalogModel(ctx, CatalogOperator, model, time.Now().Add(29*24*time.Hour), "replaced"); !errors.Is(err, ErrCatalogInvalid) {
		t.Fatalf("short withdrawal: %v", err)
	}
	if err := f.WithdrawCatalogModel(ctx, CatalogOperator, model, time.Now().Add(31*24*time.Hour), "replaced"); err != nil {
		t.Fatal(err)
	}
	var audits int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM catalog_audit WHERE target LIKE $1`, model+"%").Scan(&audits); err != nil || audits < 10 {
		t.Fatalf("audit rows: %d %v", audits, err)
	}
}

func TestPgCatalogLicenceReview(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	const model, day = "nvidia/personaplex-7b-v1", "2026-12-17"
	rel := f.release(t, "nvidia-open-model-license", "nvidia-open-model-license")
	if err := f.PutCatalogModel(ctx, CatalogOperator, model, CatalogModelInput{DisplayName: "PersonaPlex", Category: "speech_to_speech",
		PlaygroundAllowed: true}); !errors.Is(err, ErrCatalogInvalid) {
		t.Fatalf("playground without a reason: %v", err)
	}
	if err := f.PutCatalogModel(ctx, CatalogOperator, model, CatalogModelInput{DisplayName: "PersonaPlex", Category: "speech_to_speech",
		PlaygroundAllowed: true, PlaygroundReason: "user decision 2026-12-17"}); err != nil {
		t.Fatal(err)
	}
	app := "catalog-nvidia-personaplex-20261217"
	if _, err := f.AddCatalogRevision(ctx, CatalogOperator, model, revisionInput(rel.ID, day, app, true)); err != nil {
		t.Fatal(err)
	}
	f.deployCatalogApp(t, app)
	// A playground-only model publishes without a price.
	if _, err := f.PublishCatalogRevision(ctx, CatalogOperator, model, day); err != nil {
		t.Fatal(err)
	}
	if err := f.MoveCatalogAlias(ctx, CatalogOperator, model, day, "first"); err != nil {
		t.Fatal(err)
	}
	// A class change needs the reviewer and a reason, and reaches the serving revision.
	commercial := modelapi.LicenceCommercial
	if _, err := f.UpdateCatalogRelease(ctx, CatalogOperator, rel.ID, CatalogReleasePatch{LicenceClass: &commercial}); !errors.Is(err, ErrCatalogInvalid) {
		t.Fatalf("unreviewed class change: %v", err)
	}
	if _, err := f.UpdateCatalogRelease(ctx, CatalogOperator, rel.ID, CatalogReleasePatch{LicenceClass: &commercial, Reviewer: "rakshit",
		Reason: "x"}); !errors.Is(err, ErrLicenceApprovalRequired) {
		t.Fatalf("loosening review without the approval token: %v", err)
	}
	got, err := f.UpdateCatalogRelease(ctx, CatalogOperator, rel.ID, CatalogReleasePatch{LicenceClass: &commercial, Reviewer: "rakshit", Reason: "licence review 2027-01", ApprovedWithToken: true})
	if err != nil || got.LicenceClass != commercial || got.LicenceReviewedBy != "rakshit" || got.LicenceReviewedAt == nil {
		t.Fatalf("review: %+v %v", got, err)
	}
	var class string
	if err := f.pool.QueryRow(ctx, `SELECT licence_class FROM catalog_models WHERE model_id=$1`, model).Scan(&class); err != nil || class != commercial {
		t.Fatalf("model class after review: %s %v", class, err)
	}
	// Stricter again (an upstream licence change) applies at once.
	nc := modelapi.LicenceNonCommercial
	if _, err := f.UpdateCatalogRelease(ctx, CatalogOperator, rel.ID, CatalogReleasePatch{LicenceClass: &nc, Reviewer: "rakshit", Reason: "upstream changed"}); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(ctx, `SELECT licence_class FROM catalog_revisions WHERE model_id=$1`, model).Scan(&class); err != nil || class != nc {
		t.Fatalf("revision class: %s %v", class, err)
	}
}

func TestPgCatalogAppNamesAreReserved(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	other, err := f.CreateOrganization(ctx, f.owner, "customer-"+strconv.FormatInt(time.Now().UnixNano(), 36))
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO app_tenants (tenant_id) VALUES ($1) ON CONFLICT DO NOTHING`, other.ID)
	if _, err := f.Deploy(ctx, other.ID, "catalog-mine", json.RawMessage(`{}`), "d", nil); !errors.Is(err, ErrCatalogAppReserved) {
		t.Fatalf("another org took a catalog- name: %v", err)
	}
	if _, err := f.Deploy(ctx, other.ID, "catalogue", json.RawMessage(`{}`), "d", nil); err != nil {
		t.Fatalf("an ordinary name refused: %v", err)
	}
	f.deployCatalogApp(t, "catalog-ours")
	// A revision may not name another org's app.
	rel := f.release(t, "mit", "mit")
	if err := f.PutCatalogModel(ctx, CatalogOperator, "a/b", CatalogModelInput{DisplayName: "B", Category: "speech"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `INSERT INTO app_registry (app, tenant_id, spec, spec_sha256, version, state) VALUES ('catalog-theirs',$1,'{}','x',1,'active')`, other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.AddCatalogRevision(ctx, CatalogOperator, "a/b", revisionInput(rel.ID, "2026-12-17", "catalog-theirs", true)); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("foreign app accepted: %v", err)
	}
}

// reviewedGPUCost records a reviewed provider cost for a GPU type, in effect now.
func (f *catalogFixture) reviewedGPUCost(t *testing.T, gpu string, costMicros int64) {
	t.Helper()
	if _, err := f.AddGPUPrice(t.Context(), GPUPrice{GPUType: gpu, MicrosPerGPUHour: 2 * costMicros, CostMicrosPerGPUHour: costMicros, EffectiveFrom: time.Now()}); err != nil {
		t.Fatal(err)
	}
}

func TestPgCatalogPrices(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	const model, day = "qwen/qwen3-omni", "2026-12-17"
	app := "catalog-qwen-omni-20261217"
	rel := f.release(t, "apache-2.0", "apache-2.0")
	if err := f.PutCatalogModel(ctx, CatalogOperator, model, CatalogModelInput{DisplayName: "Omni", Category: "speech_to_speech"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.AddCatalogRevision(ctx, CatalogOperator, model, revisionInput(rel.ID, day, app, true)); err != nil {
		t.Fatal(err)
	}
	// No reviewed provider price for the GPU type yet: no price can be published.
	if _, err := f.AddCatalogPrice(ctx, CatalogOperator, model, day, CatalogPriceInput{}); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("priced without a reviewed GPU cost: %v", err)
	}
	f.reviewedGPUCost(t, "H100", 3_000_000)
	low := 3000
	if _, err := f.AddCatalogPrice(ctx, CatalogOperator, model, day, CatalogPriceInput{MarginBP: &low}); !errors.Is(err, ErrCatalogInvalid) {
		t.Fatalf("below the floor: %v", err)
	}
	// $3/h, 1 GPU, 10 sessions, 50% utilisation, 50% margin → 20,000 micros per minute.
	p, err := f.AddCatalogPrice(ctx, CatalogOperator, model, day, CatalogPriceInput{})
	if err != nil || p.MicrosPerMinute != 20_000 || p.UtilisationBP != 5000 || p.MarginBP != 5000 || p.BenchmarkRef != testReportSHA {
		t.Fatalf("price: %+v %v", p, err)
	}
	f.deployCatalogApp(t, app)
	if _, err := f.PublishCatalogRevision(ctx, CatalogOperator, model, day); err != nil {
		t.Fatal(err)
	}
	// On a serving revision, an increase needs 30 days' notice; a decrease applies at once.
	higher := 4000
	if _, err := f.AddCatalogPrice(ctx, CatalogOperator, model, day, CatalogPriceInput{MarginBP: &higher}); err != nil {
		t.Fatalf("decrease: %v", err)
	}
	raise := 6000
	if _, err := f.AddCatalogPrice(ctx, CatalogOperator, model, day, CatalogPriceInput{MarginBP: &raise}); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("immediate increase: %v", err)
	}
	at := time.Now().Add(31 * 24 * time.Hour)
	if _, err := f.AddCatalogPrice(ctx, CatalogOperator, model, day, CatalogPriceInput{MarginBP: &raise, EffectiveFrom: &at}); err != nil {
		t.Fatalf("announced increase: %v", err)
	}
	cur, err := catalogPriceAt(ctx, f.pool, model, day, time.Now())
	if err != nil || cur == nil || cur.MarginBP != 4000 {
		t.Fatalf("price in effect: %+v %v", cur, err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE catalog_prices SET micros_per_minute=1`); err == nil {
		t.Fatal("prices are not immutable")
	}
	if _, err := f.pool.Exec(ctx, `INSERT INTO catalog_prices (price_id, model_id, revision_id, micros_per_minute, effective_from,
gpu_type, gpu_price_id, gpu_hourly_cost_micros, gpus_per_replica, sessions_per_replica, utilisation, margin, benchmark_ref, created_by)
VALUES ('cpr_belowfloor1', $1, $2::date, 10000, clock_timestamp() + interval '40 days', 'H100', $3, 3000000, 1, 10, 0.5, 0.5, $4, 'x')`,
		model, day, p.GPUPriceID, testReportSHA); err == nil {
		t.Fatal("the schema accepted a price below the 40% floor")
	}
}
