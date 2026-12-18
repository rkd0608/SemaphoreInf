package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// Each gateway logs one admission summary a minute. CloudWatch metric filters turn its fields
// into the capacity-refusal, breaker and accrual-failure alarms in
// infra/terraform/staging/alarms.tf, so the message and field names are an interface: change
// them only together with those filters.
const (
	admissionSummaryMessage  = "gateway admission summary"
	admissionSummaryInterval = time.Minute
)

type admissionCounter interface {
	AdmissionCounts() appdir.AdmissionCounts
}

type accrualCounter interface {
	AccrualFailures() int64
	StartsUnrecorded() int64
}

// admissionSummary logs what changed since its last line.
type admissionSummary struct {
	gateway  admissionCounter
	accruals accrualCounter // nil without the realtime front door

	last         appdir.AdmissionCounts
	lastAccruals int64
	lastStarts   int64
}

func (s *admissionSummary) log(log *slog.Logger) {
	now := s.gateway.AdmissionCounts()
	var accruals, starts int64
	if s.accruals != nil {
		accruals, starts = s.accruals.AccrualFailures(), s.accruals.StartsUnrecorded()
	}
	admitted := now.Admitted - s.last.Admitted
	capacity := now.CapacityRefused - s.last.CapacityRefused
	other := now.OtherRefused - s.last.OtherRefused
	pct := 0
	if total := admitted + capacity; total > 0 {
		pct = int(capacity * 100 / total)
	}
	log.Info(admissionSummaryMessage,
		"admitted", admitted,
		"capacity_refused", capacity,
		"other_refused", other,
		"capacity_refusal_pct", pct,
		"breaker_opened", now.BreakerOpened-s.last.BreakerOpened,
		"failover_retries", now.FailoverRetries-s.last.FailoverRetries,
		"accrual_failures", accruals-s.lastAccruals,
		"billing_start_unrecorded", starts-s.lastStarts,
		"interval_seconds", int(admissionSummaryInterval/time.Second))
	s.last, s.lastAccruals, s.lastStarts = now, accruals, starts
}

// runAdmissionSummary logs a summary every interval until ctx ends.
func runAdmissionSummary(ctx context.Context, s *admissionSummary) {
	ticker := time.NewTicker(admissionSummaryInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.log(slog.Default())
		}
	}
}
