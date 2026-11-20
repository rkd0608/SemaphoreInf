package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// runCostBudgets checks every period spend budget once a minute (ADR-108, P22-A5). The alert is
// written once per period and level, so running this in every controller is safe; it is not
// enforcement, so a refusal here must never stop serving.
func runCostBudgets(ctx context.Context, store *appdir.Store) {
	check := func() {
		if _, err := store.CheckCostBudgets(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("cost budget check failed", "error", err)
		}
	}
	check()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			check()
		}
	}
}
