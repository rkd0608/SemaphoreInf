package main

import (
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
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

func TestRealtimeRateLimits(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	var cfg gateway.RealtimeConfig
	if err := realtimeRateLimits(&cfg, nil, env(nil)); err != nil || cfg.RateLimiter != nil || cfg.OrgSessionsPerMinute != 0 {
		t.Fatalf("unset turned a limit on: %+v %v", cfg, err)
	}
	if err := realtimeRateLimits(&cfg, &appdir.Store{}, env(map[string]string{"SEMA_REALTIME_ORG_SESSION_RATE": "120/30", "SEMA_REALTIME_ORG_MINT_RATE": "600/100"})); err != nil {
		t.Fatal(err)
	}
	if cfg.RateLimiter == nil || cfg.OrgSessionsPerMinute != 120 || cfg.OrgSessionBurst != 30 || cfg.OrgMintsPerMinute != 600 || cfg.KeySessionsPerMinute != 0 {
		t.Fatalf("%+v", cfg)
	}
	for _, bad := range []string{"120", "0/1", "1/0", "a/b", "1/2/3", "200000/1"} {
		if err := realtimeRateLimits(&gateway.RealtimeConfig{}, nil, env(map[string]string{"SEMA_REALTIME_KEY_SESSION_RATE": bad})); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}
