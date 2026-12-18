package appdir

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/realtime"
)

func TestPgCatalogResolverImplementsContract(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	f.reviewedGPUCost(t, "H100", 3_000_000)
	f.servingModel(t, "qwen/qwen3-omni", "2026-12-17", "apache-2.0", "catalog-qwen-omni-20261217", false)
	f.servingModel(t, "nvidia/personaplex", "2026-12-17", "nvidia-open-model-license", "catalog-nvidia-pp-20261217", true)
	f.deployCatalogAppSpec(t, "voice-plain", `{"session":{"idle_timeout_s":30,"max_duration_s":600}}`)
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
		got.AdapterVersion != "2026-12-17" || got.Ref.Raw != "qwen/qwen3-omni" || got.TestMode {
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

func TestPgCatalogResolverRequestStart(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	f.reviewedGPUCost(t, "H100", 3_000_000)
	f.servingModel(t, "qwen/a", "2026-12-17", "apache-2.0", "catalog-qwen-a-20261217", false)
	f.servingModel(t, "qwen/b", "2026-12-17", "apache-2.0", "catalog-qwen-b-20261217", false)
	r := CatalogResolver{Store: f.Store}
	start := func(model, user string, strict bool) error {
		return r.RequestStart(ctx, realtime.StartRequest{PayerOrgID: "org_free", PlaygroundUserID: user, OwnerOrgID: f.org,
			ModelRef: model, Revision: "2026-12-17", Strict: strict})
	}
	if err := start("qwen/a", "u1", true); err != nil {
		t.Fatalf("first start: %v", err)
	}
	// One start per strict user per UTC day, on any model, until midnight.
	err := start("qwen/b", "u1", true)
	var typed *realtime.Error
	if !errors.Is(err, realtime.ErrStartLimitReached) || !errors.As(err, &typed) || typed.RetryAfter <= 0 || typed.RetryAfter > 24*time.Hour {
		t.Fatalf("daily limit: %v", err)
	}
	if realtime.ErrStartLimitReached.RetryAfter != time.Hour {
		t.Fatal("the shared sentinel was modified")
	}
	if err := start("qwen/b", "u2", true); err != nil {
		t.Fatalf("another user: %v", err)
	}
	for range 3 { // paying orgs have no daily limit
		if err := start("qwen/a", "u1", false); err != nil {
			t.Fatalf("paying start: %v", err)
		}
	}
	// Past the loss cap: 503 start_unavailable (once no start is warming).
	f.exec(t, `UPDATE catalog_start_requests SET requested_at = requested_at - interval '30 minutes' WHERE model_id='qwen/a'`) // past the warm-up
	f.exec(t, `UPDATE catalog_models SET loss_micros=$1, loss_period=to_char(now() AT TIME ZONE 'UTC','YYYY-MM'), loss_swept_at=clock_timestamp()
WHERE model_id='qwen/a'`, CatalogModelLossCapMicros)
	err = start("qwen/a", "u3", false)
	if !errors.Is(err, realtime.ErrStartUnavailable) || !errors.As(err, &typed) || typed.Message != "starts paused until next month" ||
		!strings.Contains(err.Error(), "model_loss_cap") {
		t.Fatalf("loss cap: %v", err)
	}
	// The strict limit follows the user across orgs (qwen/a has no start warming; the limit is
	// checked before the cap).
	if err := r.RequestStart(ctx, realtime.StartRequest{PayerOrgID: "org_other", PlaygroundUserID: "u2", ModelRef: "qwen/a",
		Revision: "2026-12-17", Strict: true}); !errors.Is(err, realtime.ErrStartLimitReached) {
		t.Fatalf("limit across orgs: %v", err)
	}
	if err := start("qwen/nothing", "u3", false); !errors.Is(err, realtime.ErrStartUnavailable) {
		t.Fatalf("unknown model: %v", err)
	}
	// The resolver reports start-on-request for the month the cap was passed.
	f.exec(t, `UPDATE catalog_models SET start_on_request_period=to_char(now() AT TIME ZONE 'UTC','YYYY-MM') WHERE model_id='qwen/b'`)
	ref, _ := realtime.ParseModelRef("qwen/b")
	f.exec(t, `UPDATE catalog_models SET test_mode=TRUE WHERE model_id='qwen/b'`) // as the seeder sets it
	if got, err := r.Resolve(ctx, ref, realtime.Caller{OrgID: "org_free", Purpose: realtime.PurposePlayground}); err != nil || !got.StartOnRequest || !got.TestMode {
		t.Fatalf("start on request: %+v %v", got, err)
	}
}
