package appdir

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"
)

// fakeRevenue is R4-billing's session revenue, per app.
type fakeRevenue struct {
	mu    sync.Mutex
	byApp map[string]int64
}

func (f *fakeRevenue) CatalogSessionRevenueMicros(_ context.Context, apps []string, _, _ time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for _, a := range apps {
		n += f.byApp[a]
	}
	return n, nil
}

// catalogWorker records a terminated allocation of app that ran for d at hourly micro-USD.
func (f *catalogFixture) catalogWorker(t *testing.T, app string, d time.Duration, hourly int64) {
	t.Helper()
	id := "alloc-" + app + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	f.exec(t, `
INSERT INTO app_allocations (allocation_id, cluster, app, spec_sha256, state, controller_id, controller_epoch,
  created_at, updated_at, org_id, profile_id, placement, reservation)
VALUES ($1,'local',$2,'spec-a','terminated','ctl',1,
  clock_timestamp()-make_interval(secs=>$3::float8), clock_timestamp()-interval '1 second', $4,'local-h100','local',$5)`,
		id, app, d.Seconds()+1, f.org, `{"instances":1,"gpu_count":1,"gpu_type":"H100","hourly_cost_micros":`+strconv.FormatInt(hourly, 10)+`}`)
}

func TestPgCatalogLossCap(t *testing.T) {
	now := time.Now().UTC()
	if now.Day() == 1 && now.Hour() < 2 {
		t.Skip("allocations in this test start up to an hour ago and must fall in this month")
	}
	f := newCatalogFixture(t)
	ctx := t.Context()
	f.reviewedGPUCost(t, "H100", 3_000_000)
	const a, b = "qwen/a", "qwen/b"
	appA, appB := "catalog-qwen-a-20261217", "catalog-qwen-b-20261217"
	f.servingModel(t, a, "2026-12-17", "apache-2.0", appA, false)
	f.servingModel(t, b, "2026-12-17", "apache-2.0", appB, false)
	revenue := &fakeRevenue{byApp: map[string]int64{appA: 10_000_000}}

	// $250 of GPU time against $10 revenue: $240 is 80% of the $300 cap.
	f.catalogWorker(t, appA, time.Hour, 250_000_000)
	got, err := f.SweepCatalogLossCap(ctx, revenue)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Models) != 2 || got.Models[0].Model != a || got.Models[0].LossMicros != 240_000_000 || got.Models[0].StartOnRequest {
		t.Fatalf("sweep: %+v", got)
	}
	if !slices.Equal(got.Alerts, []string{a + ":80"}) {
		t.Fatalf("alerts: %v", got.Alerts)
	}
	// A second sweep repeats no alert.
	if again, err := f.SweepCatalogLossCap(ctx, revenue); err != nil || len(again.Alerts) != 0 {
		t.Fatalf("repeat: %+v %v", again, err)
	}
	// Past the model's cap it becomes start-on-request, visible to resolution.
	f.catalogWorker(t, appA, time.Hour, 100_000_000)
	got, err = f.SweepCatalogLossCap(ctx, revenue)
	if err != nil || !got.Models[0].StartOnRequest || got.Models[1].StartOnRequest || !slices.Equal(got.Alerts, []string{a + ":100"}) {
		t.Fatalf("past cap: %+v %v", got, err)
	}
	res, err := f.ResolveCatalogModel(ctx, mustRef(t, a), false)
	if err != nil || !res.StartOnRequest {
		t.Fatalf("resolution: %+v %v", res, err)
	}
	// Past the $2,000 all-preview cap every preview starts on request.
	f.catalogWorker(t, appB, time.Hour, 1_700_000_000)
	got, err = f.SweepCatalogLossCap(ctx, revenue)
	if err != nil || !got.Models[1].StartOnRequest || !slices.Contains(got.Alerts, "*:100") {
		t.Fatalf("total cap: %+v %v", got, err)
	}
	var events int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM app_events WHERE kind='catalog.loss_cap' AND tenant_id=$1`, f.org).Scan(&events); err != nil || events != 4 {
		t.Fatalf("events: %d %v", events, err)
	}
}

func TestPgCatalogCostReview(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	f.reviewedGPUCost(t, "H100", 3_000_000)
	const a, b = "qwen/a", "qwen/b"
	appA, appB := "catalog-qwen-a-20261217", "catalog-qwen-b-20261217"
	f.servingModel(t, a, "2026-12-17", "apache-2.0", appA, false)
	f.servingModel(t, b, "2026-12-17", "apache-2.0", appB, false)
	f.catalogWorker(t, appA, time.Hour, 50_000_000)
	f.catalogWorker(t, appB, time.Hour, 50_000_000)
	revenue := &fakeRevenue{byApp: map[string]int64{appA: 10_000_000, appB: 60_000_000}}
	// No review is due yet.
	if got, err := f.SweepCatalogLossCap(ctx, revenue); err != nil || len(got.PlaygroundOnly) != 0 {
		t.Fatalf("early review: %+v %v", got, err)
	}
	f.exec(t, `UPDATE catalog_models SET cost_review_due=clock_timestamp() WHERE model_id IN ('qwen/a','qwen/b')`)
	// With no ledger the review is skipped.
	if got, err := f.SweepCatalogLossCap(ctx, nil); err != nil || len(got.PlaygroundOnly) != 0 {
		t.Fatalf("review without revenue: %+v %v", got, err)
	}
	got, err := f.SweepCatalogLossCap(ctx, revenue)
	if err != nil || !slices.Equal(got.PlaygroundOnly, []string{a}) {
		t.Fatalf("review: %+v %v", got, err)
	}
	var due time.Time
	if err := f.pool.QueryRow(ctx, `SELECT cost_review_due FROM catalog_models WHERE model_id=$1`, b).Scan(&due); err != nil || time.Until(due) < 29*24*time.Hour {
		t.Fatalf("next review: %v %v", due, err)
	}
	if _, err := f.ResolveCatalogModel(ctx, mustRef(t, a), false); err == nil {
		t.Fatal("a model that failed its review still serves API callers")
	}
	// Repricing reopens the API and restarts the review window.
	low := 4000
	if _, err := f.AddCatalogPrice(ctx, CatalogOperator, a, "2026-12-17", CatalogPriceInput{MarginBP: &low}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ResolveCatalogModel(ctx, mustRef(t, a), false); err != nil {
		t.Fatalf("after repricing: %v", err)
	}
}
