package appdir

import (
	"errors"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/realtime"
)

// Test mode walks both regimes on the fake ledger with the clock helper, and never touches a
// real balance or ledger entry.

func (f *sessionFixture) testAdmission(id string, price int64) realtime.BillingAdmission {
	return realtime.BillingAdmission{SessionID: id, PayerOrgID: f.org, ModelRef: "semafore/fake-turn",
		PriceMicrosPerMinute: price, MaxSessionSeconds: 3600, Purpose: realtime.PurposeAPI}
}

func TestPgTestModeStrictWalksToHoldExhaustion(t *testing.T) {
	f := newSessionFixture(t)
	f.grant(t, 7_000_000) // a real balance that must not move
	billing := f.TestModeBilling()
	if err := f.SetTestLedger(f.ctx, f.org, RegimeStrict, 600_000); err != nil {
		t.Fatal(err)
	}
	id := f.session(t)
	acct, err := billing.Admit(f.ctx, f.testAdmission(id, sessionPrice))
	if err != nil || acct.Regime != realtime.RegimeStrict || acct.HoldRemainingMicros != 600_000 {
		t.Fatalf("admit %+v %v", acct, err)
	}
	if err := billing.Start(f.ctx, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		advance  time.Duration
		wantHold int64
	}{
		{5 * time.Minute, 300_000}, // under 5 minutes left: the gateway sends credits_low
		{4 * time.Minute, 60_000},  // one minute left: going_away
		{2 * time.Minute, 0},       // exhausted: never charged past the hold
	}
	for _, s := range steps {
		accts, err := f.AdvanceTestClock(f.ctx, f.org, s.advance)
		if err != nil {
			t.Fatal(err)
		}
		if got := accts[id]; got.HoldRemainingMicros != s.wantHold || got.BalanceMicros != s.wantHold {
			t.Fatalf("after +%v: %+v, want hold %d", s.advance, got, s.wantHold)
		}
	}
	// The gateway's own accrual adds the advanced time to its clock reading: no double count.
	if acct, err := billing.Accrue(f.ctx, id, 60); err != nil || acct.ChargedMicros != 600_000 {
		t.Fatalf("accrue %+v %v", acct, err)
	}
	f.end(t, id, "insufficient_credit", 0)
	if acct, err := billing.Settle(f.ctx, id); err != nil || acct.ChargedMicros != 600_000 || acct.HoldRemainingMicros != 0 {
		t.Fatalf("settle %+v %v", acct, err)
	}
	if f.balance(t) != 7_000_000 || len(f.sessionEntries(t, id)) != 0 {
		t.Fatalf("test mode touched the real ledger: balance %d", f.balance(t))
	}
	// A second test session at the same fake account is refused: nothing left.
	if _, err := billing.Admit(f.ctx, f.testAdmission(f.session(t), sessionPrice)); !errors.Is(err, realtime.ErrInsufficientCredit) {
		t.Fatalf("admit on an empty fake account: %v", err)
	}
}

func TestPgTestModePayingWalksToTheFloor(t *testing.T) {
	f := newSessionFixture(t)
	billing := f.TestModeBilling()
	if err := f.SetTestLedger(f.ctx, f.org, RegimePaying, 3_000_000); err != nil {
		t.Fatal(err)
	}
	// $2 a minute: floor −max($25, 15 × $2) = −$30; room starts at $33.
	id := f.session(t)
	acct, err := billing.Admit(f.ctx, f.testAdmission(id, 2_000_000))
	if err != nil || acct.Regime != realtime.RegimePaying || acct.HoldRemainingMicros != 0 || acct.FloorMicros != -30_000_000 {
		t.Fatalf("admit %+v %v", acct, err)
	}
	if err := billing.Start(f.ctx, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	accts, err := f.AdvanceTestClock(f.ctx, f.org, 13*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	got := accts[id]
	room := got.BalanceMicros - got.FloorMicros
	if got.BalanceMicros != 3_000_000-26_000_000 || room >= 5*got.BurnMicrosPerMinute {
		t.Fatalf("after 13 min %+v room %d: want under 5 minutes of burn (credits_low)", got, room)
	}
	accts, err = f.AdvanceTestClock(f.ctx, f.org, 2*time.Minute+30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	got = accts[id]
	if room := got.BalanceMicros - got.FloorMicros; room > got.BurnMicrosPerMinute*70/60 {
		t.Fatalf("after 15.5 min %+v room %d: want the cut-off window", got, room)
	}
	if _, err := f.AdvanceTestClock(f.ctx, f.org, 0); !errors.Is(err, ErrCreditInvalid) {
		t.Fatalf("zero advance: %v", err)
	}
	if err := f.SetTestLedger(f.ctx, f.org, "free", 0); !errors.Is(err, ErrCreditInvalid) {
		t.Fatalf("bad regime: %v", err)
	}
}
