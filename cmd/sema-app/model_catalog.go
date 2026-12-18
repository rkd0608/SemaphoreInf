package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/modelapi"
)

// catalogDB is the directory's model catalog (ADR-152), as the API host uses it.
type catalogDB interface {
	SeedCatalog(ctx context.Context, seed *modelapi.Catalog) (seeded, differs bool, err error)
	CatalogLegacyModels(ctx context.Context) (*modelapi.Catalog, error)
	RetireDueCatalogRevisions(ctx context.Context) (int, error)
	SweepCatalogLossCap(ctx context.Context, revenue appdir.CatalogRevenueReader) (appdir.CatalogLossReport, error)
	SeedCatalogTestModels(ctx context.Context, actor string) ([]appdir.CatalogTestModelSeed, error)
}

// catalogMaintenanceInterval is how often revisions retire and the preview loss cap is read.
const catalogMaintenanceInterval = 10 * time.Minute

// seedModelCatalog loads the JSON into empty tables, then serves the database's entries.
func seedModelCatalog(ctx context.Context, db catalogDB, seed *modelapi.Catalog) (*modelapi.Catalog, error) {
	seeded, differs, err := db.SeedCatalog(ctx, seed)
	if err != nil {
		return nil, err
	}
	if seeded {
		slog.Info("model catalog seeded from SEMA_MODEL_CATALOG", "models", len(seed.Models()))
	}
	if differs {
		slog.Warn("SEMA_MODEL_CATALOG differs from the database catalog; the database wins")
	}
	return db.CatalogLegacyModels(ctx)
}

// runCatalogMaintenance publishes the test models once their apps are deployed, retires due
// revisions and sweeps the loss cap. Each is idempotent across API hosts. Until the shared
// ledger exists, revenue is nil: cost counts as loss, so the sweep only alerts and the 30-day
// review waits.
func runCatalogMaintenance(ctx context.Context, db catalogDB) {
	pass := func() {
		if seeded, err := db.SeedCatalogTestModels(ctx, appdir.CatalogOperator); err != nil && ctx.Err() == nil {
			slog.Warn("catalog test models failed", "error", err)
		} else {
			for _, m := range seeded {
				if m.State == "seeded" {
					slog.Info("catalog test model published", "model", m.Model)
				}
			}
		}
		if n, err := db.RetireDueCatalogRevisions(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("catalog retirement failed", "error", err)
		} else if n > 0 {
			slog.Info("catalog revisions retired", "count", n)
		}
		report, err := db.SweepCatalogLossCap(ctx, nil)
		if err != nil && ctx.Err() == nil {
			slog.Warn("catalog loss cap sweep failed", "error", err)
			return
		}
		for _, alert := range report.Alerts {
			slog.Warn("catalog preview loss cap", "alert", alert, "period", report.Period, "total_loss_micros", report.TotalLossMicros)
		}
	}
	pass()
	ticker := time.NewTicker(catalogMaintenanceInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pass()
		}
	}
}
