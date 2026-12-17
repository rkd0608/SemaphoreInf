package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// The controller logs one fleet health summary a minute. CloudWatch metric filters turn its
// fields into the alarms in infra/terraform/staging/observability.tf, so the message and field
// names below are an interface: change them only together with those filters.
const (
	healthSummaryMessage  = "fleet health summary"
	healthSummaryInterval = time.Minute
	// healthUnreadyAfter is how long a GPU machine may live without a ready replica before it
	// counts as unready. A cold GPU start (boot, image pull, weights) takes up to ~15 minutes.
	healthUnreadyAfter = 20 * time.Minute
	// healthStartWindow is the start counting window; the alarm compares failures with starts.
	healthStartWindow = 15 * time.Minute
)

type healthSummaryReader interface {
	HealthSummary(ctx context.Context, unreadyAfter, window time.Duration) (appdir.HealthSummary, error)
}

func logHealthSummary(ctx context.Context, store healthSummaryReader, log *slog.Logger) {
	h, err := store.HealthSummary(ctx, healthUnreadyAfter, healthStartWindow)
	if err != nil {
		if ctx.Err() == nil {
			log.Warn("fleet health summary failed", "error", err)
		}
		return
	}
	log.Info(healthSummaryMessage,
		"gpu_allocations", h.GPUAllocations,
		"gpu_allocations_unready", h.GPUAllocationsUnready,
		"oldest_unready_minutes", h.OldestUnreadyMinutes,
		"unready_after_minutes", int(healthUnreadyAfter/time.Minute),
		"replica_starts", h.ReplicaStarts,
		"replica_start_failures", h.ReplicaStartFailures,
		"start_window_minutes", int(healthStartWindow/time.Minute))
}

// runHealthSummary logs the summary now and then every interval until ctx ends.
func runHealthSummary(ctx context.Context, store healthSummaryReader) {
	logHealthSummary(ctx, store, slog.Default())
	ticker := time.NewTicker(healthSummaryInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			logHealthSummary(ctx, store, slog.Default())
		}
	}
}
