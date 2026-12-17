package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// runComputeMeter charges customer GPU time once a minute (Plan 39 B8). Every controller runs
// it: the credit account lock serializes organizations and each interval's ledger ref is
// idempotent, so two controllers never charge one interval twice. Organizations are charged
// only once an operator sets their compute_billing_from.
func runComputeMeter(ctx context.Context, store *appdir.Store) {
	meter := func() {
		report, err := store.MeterCompute(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Warn("compute meter failed", "error", err)
			return
		}
		if report.Charges > 0 || report.Suspended > 0 || report.GraceStarted > 0 {
			slog.Info("compute meter", "charges", report.Charges, "charged_micros", report.ChargedMicros,
				"grace_started", report.GraceStarted, "suspended", report.Suspended)
		}
	}
	meter()
	ticker := time.NewTicker(appdir.ComputeMeterInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			meter()
		}
	}
}
