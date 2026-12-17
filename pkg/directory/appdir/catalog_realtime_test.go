package appdir

import (
	"errors"
	"testing"

	"github.com/semaphoreinf/platform/pkg/realtime"
)

func TestPgCatalogResolverImplementsContract(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	f.reviewedGPUCost(t, "H100", 3_000_000)
	f.servingModel(t, "qwen/qwen3-omni", "2026-12-17", "apache-2.0", "catalog-qwen-omni-20261217", false)
	f.servingModel(t, "nvidia/personaplex", "2026-12-17", "nvidia-open-model-license", "catalog-nvidia-pp-20261217", true)
	f.deployCatalogAppSpec(t, "voice-plain", `{"session":{"idle_timeout_s":30}}`)
	r := CatalogResolver{Store: f.Store}
	api := realtime.Caller{OrgID: "org_customer", Purpose: realtime.PurposeAPI}
	play := realtime.Caller{OrgID: "org_customer", Purpose: realtime.PurposePlayground}
	own := realtime.Caller{OrgID: f.org, Purpose: realtime.PurposeAPI}
	ref := func(s string) realtime.ModelRef {
		t.Helper()
		m, err := realtime.ParseModelRef(s)
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		return m
	}

	got, err := r.Resolve(ctx, ref("qwen/qwen3-omni"), api)
	if err != nil || got.ResolvedModel != "qwen/qwen3-omni@2026-12-17" || got.App != "catalog-qwen-omni-20261217" ||
		got.OwnerOrgID != f.org || got.Licence != realtime.LicenceCommercial || !got.Metered ||
		got.PriceMicrosPerMinute != 20_000 || got.MaxSessionSeconds != 3600 || got.IdleTimeoutSeconds != 120 ||
		got.AdapterVersion != "2026-12-17" || got.Ref.Raw != "qwen/qwen3-omni" {
		t.Fatalf("catalog: %+v %v", got, err)
	}
	if got, err := r.Resolve(ctx, ref("nvidia/personaplex"), play); err != nil || got.Metered || got.Licence != realtime.LicenceNeedsReview {
		t.Fatalf("playground: %+v %v", got, err)
	}
	cases := []struct {
		ref    string
		caller realtime.Caller
		want   *realtime.Error
	}{
		{"nvidia/personaplex", api, realtime.ErrNotLicensedForAPI},
		{"qwen/nothing", api, realtime.ErrModelNotFound},
		{"qwen/qwen3-omni@2026-12-18", api, realtime.ErrModelNotFound},
		{"voice-plain", own, realtime.ErrModelNotRealtime},
		{"voice-plain", api, realtime.ErrModelNotFound},
		{"catalog-qwen-omni-20261217", api, realtime.ErrModelNotFound},
	}
	for _, c := range cases {
		_, err := r.Resolve(ctx, ref(c.ref), c.caller)
		var typed *realtime.Error
		if !errors.Is(err, c.want) || !errors.As(err, &typed) {
			t.Errorf("%s as %s: %v, want %s", c.ref, c.caller.OrgID, err, c.want.Code)
		}
	}
	f.exec(t, `UPDATE catalog_models SET playground_only=TRUE WHERE model_id='qwen/qwen3-omni'`)
	if _, err := r.Resolve(ctx, ref("qwen/qwen3-omni"), api); !errors.Is(err, realtime.ErrPlaygroundOnly) {
		t.Fatalf("playground-only: %v", err)
	}
	f.exec(t, `ALTER TABLE catalog_revisions DISABLE TRIGGER catalog_revision_guard`)
	f.exec(t, `UPDATE catalog_revisions SET state='retired', deprecated_at=clock_timestamp(), retires_at=clock_timestamp() WHERE model_id='qwen/qwen3-omni'`)
	f.exec(t, `ALTER TABLE catalog_revisions ENABLE TRIGGER catalog_revision_guard`)
	var typed *realtime.Error
	if _, err := r.Resolve(ctx, ref("qwen/qwen3-omni@2026-12-17"), api); !errors.Is(err, realtime.ErrModelRetired) ||
		!errors.As(err, &typed) || typed.Message == "" {
		t.Fatalf("retired: %v", err)
	}
	if _, err := r.Resolve(ctx, realtime.ModelRef{Raw: "x"}, api); !errors.Is(err, realtime.ErrInvalidModel) {
		t.Fatalf("bad kind: %v", err)
	}
}
