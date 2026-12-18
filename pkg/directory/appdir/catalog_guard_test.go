package appdir

import (
	"errors"
	"testing"
	"time"
)

// Regression tests for the R4 review: state guards, lock-order paths, and the loss cap
// without a ledger.
func TestPgCatalogGuards(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	f.reviewedGPUCost(t, "H100", 3_000_000)
	const model, day = "qwen/qwen3-omni", "2026-12-17"
	f.servingModel(t, model, day, "apache-2.0", "catalog-qwen-omni-20261217", false)

	// Migrations re-run cleanly on a live schema and keep every guard.
	if err := f.Migrate(ctx, catalogMigrations+"0110_model_catalog.sql", catalogMigrations+"0111_catalog_prices.sql",
		catalogMigrations+"0112_catalog_loss_cap.sql"); err != nil {
		t.Fatalf("re-run: %v", err)
	}
	for _, sql := range []string{
		`UPDATE catalog_revisions SET state='candidate' WHERE model_id='qwen/qwen3-omni'`,
		`UPDATE catalog_revisions SET state='deprecated', deprecated_at=now(), retires_at=now() WHERE model_id='qwen/qwen3-omni'`,
		`DELETE FROM catalog_revisions WHERE model_id='qwen/qwen3-omni'`,
		`DELETE FROM catalog_prices`,
		`DELETE FROM catalog_audit`,
	} {
		if _, err := f.pool.Exec(ctx, sql); err == nil {
			t.Errorf("the schema allowed: %s", sql)
		}
	}
	// A candidate cannot take the alias, even written directly.
	rel := f.release(t, "apache-2.0", "apache-2.0")
	if _, err := f.AddCatalogRevision(ctx, CatalogOperator, model, revisionInput(rel.ID, "2026-12-18", "catalog-qwen-omni-20261218", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE catalog_models SET alias_revision='2026-12-18' WHERE model_id=$1`, model); err == nil {
		t.Fatal("the alias pointed at a candidate")
	}
	// A rejected release never publishes.
	rejected := "rejected"
	if _, err := f.UpdateCatalogRelease(ctx, CatalogOperator, rel.ID, CatalogReleasePatch{State: &rejected}); err != nil {
		t.Fatal(err)
	}
	f.deployCatalogApp(t, "catalog-qwen-omni-20261218")
	if _, err := f.AddCatalogPrice(ctx, CatalogOperator, model, "2026-12-18", CatalogPriceInput{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.PublishCatalogRevision(ctx, CatalogOperator, model, "2026-12-18"); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("a rejected release published: %v", err)
	}
	// The owner org cannot move once catalog revisions exist.
	other, err := f.CreateOrganization(ctx, f.owner, "other-owner")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.SetCatalogOwnerOrg(ctx, CatalogOperator, other.ID); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("owner moved: %v", err)
	}
	// A future-dated price does not satisfy publishing.
	rel2 := f.release(t, "apache-2.0", "apache-2.0")
	if _, err := f.AddCatalogRevision(ctx, CatalogOperator, model, revisionInput(rel2.ID, "2026-12-19", "catalog-qwen-omni-20261219", true)); err != nil {
		t.Fatal(err)
	}
	f.deployCatalogApp(t, "catalog-qwen-omni-20261219")
	later := time.Now().Add(time.Hour)
	if _, err := f.AddCatalogPrice(ctx, CatalogOperator, model, "2026-12-19", CatalogPriceInput{EffectiveFrom: &later}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.PublishCatalogRevision(ctx, CatalogOperator, model, "2026-12-19"); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("published on a future price: %v", err)
	}
}

func TestPgCatalogReviewReopensOnlyOnAliasPriceCut(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	f.reviewedGPUCost(t, "H100", 3_000_000)
	const model, day = "qwen/a", "2026-12-17"
	f.servingModel(t, model, day, "apache-2.0", "catalog-qwen-a-20261217", false)
	f.exec(t, `UPDATE catalog_models SET playground_only=TRUE, playground_only_reason='review' WHERE model_id=$1`, model)
	raise, at := 6000, time.Now().Add(31*24*time.Hour)
	if _, err := f.AddCatalogPrice(ctx, CatalogOperator, model, day, CatalogPriceInput{MarginBP: &raise, EffectiveFrom: &at}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ResolveCatalogModel(ctx, mustRef(t, model), false); !errors.Is(err, ErrCatalogPlaygroundOnly) {
		t.Fatalf("an announced increase reopened the API: %v", err)
	}
	same := 5000
	if _, err := f.AddCatalogPrice(ctx, CatalogOperator, model, day, CatalogPriceInput{MarginBP: &same}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ResolveCatalogModel(ctx, mustRef(t, model), false); !errors.Is(err, ErrCatalogPlaygroundOnly) {
		t.Fatalf("an unchanged price reopened the API: %v", err)
	}
}

func TestPgCatalogLossCapWithoutLedgerOnlyAlerts(t *testing.T) {
	now := time.Now().UTC()
	if now.Day() == 1 && now.Hour() < 2 {
		t.Skip("allocations in this test start up to an hour ago and must fall in this month")
	}
	f := newCatalogFixture(t)
	ctx := t.Context()
	f.reviewedGPUCost(t, "H100", 3_000_000)
	app := "catalog-qwen-a-20261217"
	f.servingModel(t, "qwen/a", "2026-12-17", "apache-2.0", app, false)
	f.catalogWorker(t, app, time.Hour, 400_000_000)
	got, err := f.SweepCatalogLossCap(ctx, nil)
	if err != nil || len(got.Alerts) != 1 || got.Models[0].StartOnRequest {
		t.Fatalf("no ledger: %+v %v", got, err)
	}
}
