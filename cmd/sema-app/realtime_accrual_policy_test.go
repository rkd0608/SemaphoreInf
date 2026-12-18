package main

import (
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/gateway"
)

func TestRealtimeAccrualPolicy(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	var cfg gateway.RealtimeConfig
	if err := realtimeAccrualPolicy(&cfg, env(nil)); err != nil || cfg.StrictAccrualTolerance != 0 || cfg.PaidAccrualFailureCap != 0 {
		t.Fatalf("unset changed the policy: %+v %v", cfg, err)
	}
	if err := realtimeAccrualPolicy(&cfg, env(map[string]string{
		"SEMA_REALTIME_STRICT_ACCRUAL_TOLERANCE":    "2m",
		"SEMA_REALTIME_PAID_ACCRUAL_FAILURE_CAP":    "5",
		"SEMA_REALTIME_PAID_ACCRUAL_FAILURE_WINDOW": "5m",
	})); err != nil {
		t.Fatal(err)
	}
	if cfg.StrictAccrualTolerance != 2*time.Minute || cfg.PaidAccrualFailureCap != 5 || cfg.PaidAccrualFailureWindow != 5*time.Minute {
		t.Fatalf("%+v", cfg)
	}
	for _, bad := range []map[string]string{
		{"SEMA_REALTIME_STRICT_ACCRUAL_TOLERANCE": "soon"},
		{"SEMA_REALTIME_STRICT_ACCRUAL_TOLERANCE": "-1s"},
		{"SEMA_REALTIME_PAID_ACCRUAL_FAILURE_WINDOW": "2h"},
		{"SEMA_REALTIME_PAID_ACCRUAL_FAILURE_CAP": "-1"},
	} {
		if err := realtimeAccrualPolicy(&gateway.RealtimeConfig{}, env(bad)); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
}
