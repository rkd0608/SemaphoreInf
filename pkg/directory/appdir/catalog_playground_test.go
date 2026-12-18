package appdir

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/modelapi"
)

// Plan 39 §9a: test models, console fields and cold-start accounting.

const pinnedFake = "registry.example/semafore-realtime-fake@sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func (f *catalogFixture) runningReplica(t *testing.T, app string) {
	t.Helper()
	f.exec(t, `
INSERT INTO app_allocations (allocation_id, cluster, app, spec_sha256, state, controller_id, controller_epoch,
  created_at, updated_at, org_id, profile_id, placement, reservation)
VALUES ($1,'local',$2,'spec-a','running','ctl',1, clock_timestamp(), clock_timestamp(), $3,'local-h100','local',
  '{"instances":1,"gpu_count":1,"gpu_type":"H100","hourly_cost_micros":1}')`,
		"alloc-"+app+"-"+strconv.FormatInt(time.Now().UnixNano(), 36), app, f.org)
}

func TestPgCatalogTestModels(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	spec := func(image string) string {
		return `{"image":"` + image + `","session":{"realtime_adapter":"2026-12-17","idle_timeout_s":120,"max_duration_s":3600}}`
	}
	f.deployCatalogAppSpec(t, "catalog-semafore-echo-20261217", spec(pinnedFake))
	f.deployCatalogAppSpec(t, "catalog-semafore-fake-turn-20261217", spec(pinnedFake))
	f.deployCatalogAppSpec(t, "catalog-semafore-fake-duplex-20261217", spec("localhost/semafore-realtime-fake:dev"))

	got, err := f.SeedCatalogTestModels(ctx, CatalogOperator)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"semafore/echo": "seeded", "semafore/fake-turn": "seeded", "semafore/fake-duplex": "pending"}
	for _, s := range got {
		if want[s.Model] != s.State {
			t.Errorf("%s: %+v", s.Model, s)
		}
	}
	if again, err := f.SeedCatalogTestModels(ctx, CatalogOperator); err != nil || again[0].State != "present" || again[2].State != "pending" {
		t.Fatalf("second seed: %+v %v", again, err)
	}

	// test_mode is set only when the seeder creates the model: an update never changes it, and
	// a test model serves only Semafore's own release.
	if err := f.PutCatalogModel(ctx, CatalogOperator, "semafore/echo", CatalogModelInput{DisplayName: "Echo", Category: "speech_to_speech",
		Status: "live", PlaygroundAllowed: true, PlaygroundReason: "test"}); err != nil {
		t.Fatal(err)
	}
	if r, err := f.ResolveCatalogModel(ctx, mustRef(t, "semafore/echo"), false); err != nil || !r.TestMode {
		t.Fatalf("an update cleared test_mode: %+v %v", r, err)
	}
	hf := f.release(t, "apache-2.0", "apache-2.0")
	if _, err := f.AddCatalogRevision(ctx, CatalogOperator, "semafore/echo", revisionInput(hf.ID, "2026-12-18", "catalog-semafore-echo-20261218", true)); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("a test model took a Hugging Face release: %v", err)
	}
	// A test model resolves for API callers too, free.
	res, err := f.ResolveCatalogModel(ctx, mustRef(t, "semafore/fake-turn"), false)
	if err != nil || !res.TestMode || res.MicrosPerMinute != 0 || res.App != "catalog-semafore-fake-turn-20261217" {
		t.Fatalf("resolve: %+v %v", res, err)
	}
	if _, err := f.AddCatalogPrice(ctx, CatalogOperator, "semafore/echo", "2026-12-17", CatalogPriceInput{}); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("priced a test model: %v", err)
	}
	d, err := f.CatalogPublicModel(ctx, mustRef(t, "semafore/echo"))
	if err != nil || !d.TestMode || d.StatusLine != "Test model · CPU fake · free · revision 2026-12-17" || len(d.ControlSchema) < 100 ||
		!strings.Contains(string(d.ControlSchema), `"controls"`) || !d.PlaygroundAllowed || d.Price != nil {
		t.Fatalf("detail: %+v %v", d.RealtimeEntry, err)
	}
	// Starts of test models are never charged.
	dec, err := f.RecordCatalogStartRequest(ctx, CatalogStartRequest{Model: "semafore/echo", Revision: "2026-12-17", OrgID: "org_x", Purpose: "playground"})
	if err != nil || !dec.Admitted || dec.EstimatedCostMicros != 0 {
		t.Fatalf("test start: %+v %v", dec, err)
	}
}

func TestPgCatalogConsoleFields(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	f.reviewedGPUCost(t, "H100", 3_000_000)
	const app = "catalog-qwen-omni-20261217"
	f.servingModel(t, "qwen/qwen3-omni", "2026-12-17", "apache-2.0", app, false)
	f.servingModel(t, "nvidia/personaplex", "2026-12-17", "nvidia-open-model-license", "catalog-nvidia-pp-20261217", true)
	samples := []modelapi.Sample{{URL: "https://cdn.example/qwen/1.opus", Label: "Booking a table", DurationS: 31.5}}
	if err := f.SetCatalogRevisionSamples(ctx, CatalogOperator, "qwen/qwen3-omni", "2026-12-17", samples); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]modelapi.Sample{{{URL: "http://cdn.example/x", Label: "x"}}, {{URL: "https://cdn.example/x"}}} {
		if err := f.SetCatalogRevisionSamples(ctx, CatalogOperator, "qwen/qwen3-omni", "2026-12-17", bad); !errors.Is(err, ErrCatalogInvalid) {
			t.Errorf("bad sample %+v: %v", bad, err)
		}
	}
	list, err := f.CatalogPublicModels(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("list: %+v %v", list, err)
	}
	pp, qwen := list[0], list[1]
	if qwen.ReplicaState != modelapi.ReplicaCold || len(qwen.Samples) != 1 || qwen.Samples[0].Label != "Booking a table" ||
		qwen.LicenceBadge != "Commercial" || qwen.PlaygroundAllowed || qwen.TestMode ||
		qwen.StatusLine != "Preview · stock engine · no SLA · revision 2026-12-17 · may be withdrawn with 30 days' notice · Starts on request (~20 min)" {
		t.Fatalf("qwen: %+v", qwen)
	}
	if !pp.PlaygroundAllowed || !strings.Contains(pp.StatusLine, "Non-commercial: playground and benchmarks only") || pp.Samples == nil {
		t.Fatalf("personaplex: %+v", pp)
	}
	f.runningReplica(t, app)
	d, err := f.CatalogPublicModel(ctx, mustRef(t, "qwen/qwen3-omni"))
	if err != nil || d.ReplicaState != modelapi.ReplicaWarm || strings.Contains(d.StatusLine, "Starts on request") {
		t.Fatalf("warm: %+v %v", d.RealtimeEntry, err)
	}
}

func TestPgCatalogColdStartLossCap(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	f.reviewedGPUCost(t, "H100", 3_000_000) // one start: 3 $/h x 1 GPU x 20 min = $1
	f.servingModel(t, "qwen/a", "2026-12-17", "apache-2.0", "catalog-qwen-a-20261217", false)
	f.servingModel(t, "qwen/b", "2026-12-17", "apache-2.0", "catalog-qwen-b-20261217", false)
	period := time.Now().UTC().Format("2006-01")
	setLoss := func(model string, loss int64) {
		f.exec(t, `UPDATE catalog_models SET loss_micros=$2, loss_period=$3, loss_swept_at=clock_timestamp() WHERE model_id=$1`, model, loss, period)
	}
	start := func(model, purpose string) (CatalogStartDecision, error) {
		return f.RecordCatalogStartRequest(ctx, CatalogStartRequest{Model: model, Revision: "2026-12-17", OrgID: "org_x", UserID: "u1", Purpose: purpose})
	}

	setLoss("qwen/a", CatalogModelLossCapMicros-1_500_000)
	d, err := start("qwen/a", "playground")
	if err != nil || !d.Admitted || d.EstimatedCostMicros != 1_000_000 || d.ModelLossMicros != CatalogModelLossCapMicros-1_500_000 {
		t.Fatalf("first start: %+v %v", d, err)
	}
	// The admitted start's estimate counts until the next sweep, so the second passes the cap.
	d, err = start("qwen/a", "api")
	if !errors.Is(err, ErrCatalogStartRefused) || d.Refusal != CatalogStartRefusedModelCap || d.ModelLossMicros != CatalogModelLossCapMicros-500_000 {
		t.Fatalf("second start: %+v %v", d, err)
	}
	// A sweep replaces the estimates with the real cost (none here), reopening starts. A start
	// within one warm-up before the sweep still counts: the sweep may not have seen its cost.
	if _, err := f.SweepCatalogLossCap(ctx, &fakeRevenue{}); err != nil {
		t.Fatal(err)
	}
	if d, err := start("qwen/a", "playground"); err != nil || !d.Admitted || d.ModelLossMicros != 1_000_000 {
		t.Fatalf("after sweep: %+v %v", d, err)
	}
	f.exec(t, `UPDATE catalog_start_requests SET requested_at = requested_at - interval '1 hour'`)
	if _, err := f.SweepCatalogLossCap(ctx, &fakeRevenue{}); err != nil {
		t.Fatal(err)
	}
	if d, err := start("qwen/a", "playground"); err != nil || d.ModelLossMicros != 0 {
		t.Fatalf("after a later sweep: %+v %v", d, err)
	}
	// Without the revenue ledger the sweep's gross cost does not close starts.
	f.catalogWorker(t, "catalog-qwen-a-20261217", time.Hour, 400_000_000)
	if _, err := f.SweepCatalogLossCap(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if d, err := start("qwen/a", "playground"); err != nil || !d.Admitted {
		t.Fatalf("no ledger: %+v %v", d, err)
	}
	// The all-preview cap.
	setLoss("qwen/b", CatalogTotalLossCapMicros-500_000)
	if d, err := start("qwen/a", "playground"); !errors.Is(err, ErrCatalogStartRefused) || d.Refusal != CatalogStartRefusedTotalCap {
		t.Fatalf("total cap: %+v %v", d, err)
	}
	var admitted, refused int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE admitted), count(*) FILTER (WHERE NOT admitted) FROM catalog_start_requests`).Scan(&admitted, &refused); err != nil {
		t.Fatal(err)
	}
	if admitted != 4 || refused != 2 {
		t.Fatalf("recorded %d admitted, %d refused", admitted, refused)
	}
	if _, err := f.RecordCatalogStartRequest(ctx, CatalogStartRequest{Model: "qwen/a", Revision: "2026-12-17", OrgID: "org_x", Purpose: "batch"}); !errors.Is(err, ErrCatalogInvalid) {
		t.Fatalf("bad purpose: %v", err)
	}
}
