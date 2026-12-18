package appdir

import (
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/modelapi"
)

// servingModel publishes one revision behind the alias and makes the model live.
func (f *catalogFixture) servingModel(t *testing.T, model, day, licence, app string, playground bool) CatalogRelease {
	t.Helper()
	ctx := t.Context()
	rel := f.release(t, licence, licence)
	in := CatalogModelInput{DisplayName: "M", Category: "speech_to_speech", PlaygroundAllowed: playground}
	if playground {
		in.PlaygroundReason = "user decision 2026-12-17"
	}
	if err := f.PutCatalogModel(ctx, CatalogOperator, model, in); err != nil {
		t.Fatal(err)
	}
	if _, err := f.AddCatalogRevision(ctx, CatalogOperator, model, revisionInput(rel.ID, day, app, true)); err != nil {
		t.Fatal(err)
	}
	f.deployCatalogAppSpec(t, app, `{"session":{"realtime_adapter":"2026-12-17","idle_timeout_s":120,"max_duration_s":3600}}`)
	if rel.LicenceClass == modelapi.LicenceCommercial {
		if _, err := f.AddCatalogPrice(ctx, CatalogOperator, model, day, CatalogPriceInput{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.PublishCatalogRevision(ctx, CatalogOperator, model, day); err != nil {
		t.Fatal(err)
	}
	if err := f.MoveCatalogAlias(ctx, CatalogOperator, model, day, "first"); err != nil {
		t.Fatal(err)
	}
	in.Status = "live"
	if err := f.PutCatalogModel(ctx, CatalogOperator, model, in); err != nil {
		t.Fatal(err)
	}
	return rel
}

// deployCatalogAppSpec deploys app through DeployOrgApp, as the catalog org's operator does:
// the echo example as a pinned-image realtime app, with overlay's top-level fields replacing
// the example's and its session fields replacing the example's session.
func (f *catalogFixture) deployCatalogAppSpec(t *testing.T, app, overlay string) {
	t.Helper()
	_, raw := echoSpecAs(t, "websocket", nil)
	var spec, extra map[string]any
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(overlay), &extra); err != nil {
		t.Fatal(err)
	}
	spec["name"], spec["image"], spec["path"], spec["sessions_per_replica"], spec["recycle"] = app, pinnedFake, "/v1/realtime", 8, "reuse"
	session, _ := spec["session"].(map[string]any)
	if session == nil {
		session = map[string]any{}
	}
	for k, v := range extra {
		if k != "session" {
			spec[k] = v
			continue
		}
		session = map[string]any{}
		for sk, sv := range v.(map[string]any) {
			session[sk] = sv
		}
	}
	spec["session"] = session
	full, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseLocalOrgSpec(app, full)
	if err != nil {
		t.Fatalf("spec %s: %v", app, err)
	}
	digest, err := parsed.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.DeployOrgApp(t.Context(), f.owner, f.org, app, full, digest, nil); err != nil {
		t.Fatalf("deploy %s: %v", app, err)
	}
}

func mustRef(t *testing.T, s string) modelapi.CatalogRef {
	t.Helper()
	ref, err := modelapi.ParseCatalogRef(s)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func TestPgCatalogResolve(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	f.reviewedGPUCost(t, "H100", 3_000_000)
	f.servingModel(t, "qwen/qwen3-omni", "2026-12-17", "apache-2.0", "catalog-qwen-omni-20261217", false)
	f.servingModel(t, "nvidia/personaplex", "2026-12-17", "nvidia-open-model-license", "catalog-nvidia-pp-20261217", true)
	f.servingModel(t, "lab/research", "2026-12-17", "cc-by-nc-4.0", "catalog-lab-research-20261217", false)

	got, err := f.ResolveCatalogModel(ctx, mustRef(t, "qwen/qwen3-omni"), false)
	if err != nil || got.ResolvedModel != "qwen/qwen3-omni@2026-12-17" || got.App != "catalog-qwen-omni-20261217" ||
		got.OwnerOrg != f.org || got.MicrosPerMinute != 20_000 || got.LicenceClass != "commercial" ||
		got.AdapterVersion != "2026-12-17" || got.MaxSessionSeconds != 3600 || got.IdleTimeoutSeconds != 120 || len(got.Capabilities) == 0 {
		t.Fatalf("alias: %+v %v", got, err)
	}
	if got, err := f.ResolveCatalogModel(ctx, mustRef(t, "qwen/qwen3-omni@2026-12-17"), false); err != nil || got.Revision != "2026-12-17" {
		t.Fatalf("pinned: %+v %v", got, err)
	}
	cases := []struct {
		ref        string
		playground bool
		want       error
	}{
		{"qwen/qwen3-omni@2026-12-18", false, ErrNotFound},
		{"qwen/nothing", false, ErrNotFound},
		{"nvidia/personaplex", false, ErrCatalogNotLicensed},
		{"lab/research", false, ErrCatalogNotLicensed},
		// non_commercial without playground_allowed stays closed even to the playground.
		{"lab/research", true, ErrCatalogNotLicensed},
	}
	for _, c := range cases {
		if _, err := f.ResolveCatalogModel(ctx, mustRef(t, c.ref), c.playground); !errors.Is(err, c.want) {
			t.Errorf("%s (playground %v): %v, want %v", c.ref, c.playground, err, c.want)
		}
	}
	// A playground grant opens a needs_review model the operator allowed; it is unmetered
	// while the model has no price.
	pp, err := f.ResolveCatalogModel(ctx, mustRef(t, "nvidia/personaplex"), true)
	if err != nil || pp.MicrosPerMinute != 0 || pp.LicenceClass != modelapi.LicenceNeedsReview {
		t.Fatalf("playground: %+v %v", pp, err)
	}
	// The 30-day review's playground-only flag refuses API callers only.
	f.exec(t, `UPDATE catalog_models SET playground_only=TRUE WHERE model_id='qwen/qwen3-omni'`)
	if _, err := f.ResolveCatalogModel(ctx, mustRef(t, "qwen/qwen3-omni"), false); !errors.Is(err, ErrCatalogPlaygroundOnly) {
		t.Fatalf("playground-only: %v", err)
	}
	f.exec(t, `UPDATE catalog_models SET playground_only=FALSE WHERE model_id='qwen/qwen3-omni'`)
	// A pinned revision past retires_at is 410 with its replacement.
	f.exec(t, `ALTER TABLE catalog_revisions DISABLE TRIGGER catalog_revision_guard`)
	f.exec(t, `UPDATE catalog_revisions SET state='retired', deprecated_at=clock_timestamp(), retires_at=clock_timestamp() WHERE model_id='qwen/qwen3-omni'`)
	f.exec(t, `ALTER TABLE catalog_revisions ENABLE TRIGGER catalog_revision_guard`)
	var retired *CatalogRetiredError
	if _, err := f.ResolveCatalogModel(ctx, mustRef(t, "qwen/qwen3-omni@2026-12-17"), false); !errors.As(err, &retired) {
		t.Fatalf("retired: %v", err)
	}
	// A withdrawn model disappears at withdraws_at.
	f.exec(t, `UPDATE catalog_models SET withdraws_at=clock_timestamp() WHERE model_id='nvidia/personaplex'`)
	if _, err := f.ResolveCatalogModel(ctx, mustRef(t, "nvidia/personaplex"), true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("withdrawn: %v", err)
	}
}

func TestPgResolveOrgApp(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	f.deployCatalogAppSpec(t, "voice-rt", `{"session":{"realtime_adapter":"2026-12-17","idle_timeout_s":30,"max_duration_s":600}}`)
	f.deployCatalogAppSpec(t, "voice-plain", `{"session":{"idle_timeout_s":30,"max_duration_s":600}}`)
	got, err := f.ResolveOrgApp(ctx, f.org, "voice-rt")
	if err != nil || got.App != "voice-rt" || got.MaxSessionSeconds != 600 || got.IdleTimeoutSeconds != 30 || got.MicrosPerMinute != 0 {
		t.Fatalf("own app: %+v %v", got, err)
	}
	if _, err := f.ResolveOrgApp(ctx, f.org, "voice-plain"); !errors.Is(err, ErrCatalogNotRealtime) {
		t.Fatalf("not realtime: %v", err)
	}
	other := "other-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	for _, app := range []string{"voice-rt", "voice-plain", "nothing"} {
		if _, err := f.ResolveOrgApp(ctx, other, app); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s from another org: %v", app, err)
		}
	}
}
