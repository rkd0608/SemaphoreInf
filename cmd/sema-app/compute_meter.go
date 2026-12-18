package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// rateBucketIdle is how long a shared rate bucket may go untouched before it is pruned.
const rateBucketIdle = 24 * time.Hour

// runComputeMeter charges customer GPU time once a minute (Plan 39 B8) and settles realtime
// sessions whose gateway was lost (ADR-151 §11.5). Every controller runs it: the credit account
// lock serializes organizations and every ledger ref is idempotent, so two controllers never
// charge one interval or one session twice. GPU time is charged only once an operator sets the
// organization's compute_billing_from.
func runComputeMeter(ctx context.Context, store *appdir.Store) {
	meter := func() {
		report, err := store.MeterCompute(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Warn("compute meter failed", "error", err)
		}
		settled, err := store.SettleEndedSessions(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Warn("session settlement failed", "error", err)
		}
		// Shared rate buckets idle a day are full again (any sane rate refills by then).
		if _, err := store.PruneRateBuckets(ctx, rateBucketIdle); err != nil && ctx.Err() == nil {
			slog.Warn("rate bucket prune failed", "error", err)
		}
		// Refusal scores idle a day have decayed to nothing (half-lives are seconds to minutes).
		if _, err := store.PruneRefusalDemand(ctx, rateBucketIdle); err != nil && ctx.Err() == nil {
			slog.Warn("refusal demand prune failed", "error", err)
		}
		if report.Charges > 0 || report.Suspended > 0 || report.Warned > 0 || settled > 0 {
			slog.Info("compute meter", "charges", report.Charges, "charged_micros", report.ChargedMicros,
				"warned", report.Warned, "suspended", report.Suspended, "sessions_settled", settled)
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
