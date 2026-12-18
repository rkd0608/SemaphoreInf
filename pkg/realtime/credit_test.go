package realtime

import (
	"testing"
	"time"
)

func TestDecideCredit(t *testing.T) {
	const price = 60_000 // 1000 micros a second
	horizon := time.Minute
	tests := []struct {
		name string
		in   CreditState
		want CreditDecision
	}{
		{"unmetered", CreditState{}, CreditDecision{}},
		{"paying healthy", CreditState{Account: Account{Regime: RegimePaying, BalanceMicros: 10_000_000, FloorMicros: -25_000_000, BurnMicrosPerMinute: price}, PriceMicrosPerMinute: price},
			CreditDecision{TimeLeft: 35000 * time.Second}},
		{"paying low under five minutes of burn", CreditState{Account: Account{Regime: RegimePaying, BalanceMicros: 200_000, FloorMicros: -25_000_000, BurnMicrosPerMinute: price}, PriceMicrosPerMinute: price},
			CreditDecision{Low: true, TimeLeft: 25200 * time.Second}},
		{"paying near floor is cut with notice", CreditState{Account: Account{Regime: RegimePaying, BalanceMicros: -24_950_000, FloorMicros: -25_000_000, BurnMicrosPerMinute: price}, PriceMicrosPerMinute: price},
			CreditDecision{Low: true, Cut: true, TimeLeft: 50 * time.Second}},
		{"paying at floor still gets the margin", CreditState{Account: Account{Regime: RegimePaying, BalanceMicros: -25_000_000, FloorMicros: -25_000_000, BurnMicrosPerMinute: price}, PriceMicrosPerMinute: price},
			CreditDecision{Low: true, Cut: true, TimeLeft: CutMargin}},
		{"paying burn counts other sessions", CreditState{Account: Account{Regime: RegimePaying, BalanceMicros: -24_000_000, FloorMicros: -25_000_000, BurnMicrosPerMinute: 20 * price}, PriceMicrosPerMinute: price},
			CreditDecision{Low: true, Cut: true, TimeLeft: 50 * time.Second}},
		{"strict covered", CreditState{Account: Account{Regime: RegimeStrict, HoldRemainingMicros: 600_000}, PriceMicrosPerMinute: price},
			CreditDecision{TimeLeft: 600 * time.Second}},
		{"strict under five minutes is low", CreditState{Account: Account{Regime: RegimeStrict, HoldRemainingMicros: 200_000}, PriceMicrosPerMinute: price},
			CreditDecision{Low: true, TimeLeft: 200 * time.Second}},
		{"strict exhaustion is exact", CreditState{Account: Account{Regime: RegimeStrict, HoldRemainingMicros: 5_000}, PriceMicrosPerMinute: price},
			CreditDecision{Low: true, Cut: true, TimeLeft: 5 * time.Second}},
		{"spend cap binds before balance", CreditState{Account: Account{Regime: RegimePaying, BalanceMicros: 10_000_000, FloorMicros: -25_000_000, BurnMicrosPerMinute: price, ChargedMicros: 450_000}, PriceMicrosPerMinute: price, MaxSpendMicros: 500_000},
			CreditDecision{Low: true, Cut: true, TimeLeft: 50 * time.Second}},
		{"spend cap reached", CreditState{Account: Account{Regime: RegimeStrict, HoldRemainingMicros: 1_000_000, ChargedMicros: 500_000}, PriceMicrosPerMinute: price, MaxSpendMicros: 500_000},
			CreditDecision{Low: true, Cut: true, TimeLeft: 0}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := DecideCredit(tt.in, horizon); got != tt.want {
				t.Fatalf("DecideCredit = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestDecideCreditHugeBalanceDoesNotOverflow(t *testing.T) {
	got := DecideCredit(CreditState{Account: Account{Regime: RegimePaying, BalanceMicros: 1 << 62, BurnMicrosPerMinute: 1}, PriceMicrosPerMinute: 1}, time.Minute)
	if got.Cut || got.Low || got.TimeLeft != maxTimeLeft {
		t.Fatalf("got %+v", got)
	}
}

func TestGrantConnectRefPinsRevision(t *testing.T) {
	ref, err := GrantTerms{ModelRef: "qwen/qwen3-omni", Revision: "2026-12-17"}.ConnectRef()
	if err != nil || ref.Raw != "qwen/qwen3-omni@2026-12-17" {
		t.Fatalf("ref = %+v, %v", ref, err)
	}
	app, err := GrantTerms{ModelRef: "voice"}.ConnectRef()
	if err != nil || app.App != "voice" {
		t.Fatalf("app = %+v, %v", app, err)
	}
}
