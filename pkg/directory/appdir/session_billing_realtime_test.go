package appdir

import (
	"errors"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/realtime"
)

// The gateway's contract (pkg/realtime) over the directory's billing: refusals carry the
// /v1/realtime error codes and a session runs admit → start → accrue → settle.
func TestPgRealtimeBillingImplementsTheGatewayContract(t *testing.T) {
	f := newSessionFixture(t)
	var billing realtime.SessionBilling = f.RealtimeBilling()
	admission := func(id string) realtime.BillingAdmission {
		return realtime.BillingAdmission{SessionID: id, PayerOrgID: f.org, OwnerOrgID: "org_semafore", App: f.app,
			ModelRef: "semafore/voice-preview", Revision: "2026-12-01", PriceMicrosPerMinute: sessionPrice,
			MaxSessionSeconds: 600, Purpose: realtime.PurposeAPI}
	}
	if _, err := billing.Admit(f.ctx, admission(f.session(t))); !errors.Is(err, realtime.ErrInsufficientCredit) {
		t.Fatalf("no credit: %v", err)
	}
	var rerr *realtime.Error
	if _, err := billing.Admit(f.ctx, admission(f.session(t))); !errors.As(err, &rerr) || rerr.Status != 402 {
		t.Fatalf("refusal is not a 402 realtime error: %v", err)
	}
	f.grant(t, 1_000_000)
	id := f.session(t)
	acct, err := billing.Admit(f.ctx, admission(id))
	if err != nil || acct.Regime != realtime.RegimeStrict || acct.HoldRemainingMicros != 600_000 {
		t.Fatalf("admit %+v %v", acct, err)
	}
	if err := billing.Start(f.ctx, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	if acct, err = billing.Accrue(f.ctx, id, 60); err != nil || acct.ChargedMicros != 60_000 || acct.BurnMicrosPerMinute != sessionPrice {
		t.Fatalf("accrue %+v %v", acct, err)
	}
	if _, err := billing.Settle(f.ctx, id); !errors.Is(err, ErrSessionNotReleased) {
		t.Fatalf("settle before release: %v", err)
	}
	f.end(t, id, "client_closed", 61*time.Second)
	if acct, err = billing.Settle(f.ctx, id); err != nil || acct.ChargedMicros != 61_000 || acct.HoldRemainingMicros != 0 {
		t.Fatalf("settle %+v %v", acct, err)
	}
	if err := billing.Start(f.ctx, "ses_unknown", time.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown session: %v", err)
	}
	// Payer cap through the contract.
	f.payingGrant(t, 100_000_000)
	for range SessionConcurrencyDefault {
		if _, err := billing.Admit(f.ctx, admission(f.session(t))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := billing.Admit(f.ctx, admission(f.session(t))); !errors.Is(err, realtime.ErrConcurrencyLimit) {
		t.Fatalf("cap: %v", err)
	}
}
