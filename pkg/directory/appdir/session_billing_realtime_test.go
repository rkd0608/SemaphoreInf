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

// The gateway relies on Admit for both playground limits: one live playground session per user,
// and playground sessions counting toward the payer's cap of 20 (the adapter's default).
func TestPgRealtimePlaygroundCountsTowardThePayerCap(t *testing.T) {
	f := newSessionFixture(t)
	f.payingGrant(t, 100_000_000)
	var billing realtime.SessionBilling = f.RealtimeBilling()
	admission := func(id string, playground bool) realtime.BillingAdmission {
		a := realtime.BillingAdmission{SessionID: id, PayerOrgID: f.org, OwnerOrgID: "org_semafore", App: f.app,
			ModelRef: "semafore/voice-preview", Revision: "2026-12-01", PriceMicrosPerMinute: sessionPrice,
			MaxSessionSeconds: 600, Purpose: realtime.PurposeAPI}
		if playground {
			a.Purpose, a.PlaygroundUserID = realtime.PurposePlayground, f.owner
		}
		return a
	}
	if _, err := billing.Admit(f.ctx, admission(f.session(t), true)); err != nil {
		t.Fatalf("playground session: %v", err)
	}
	var api []string
	for range SessionConcurrencyDefault - 1 {
		id := f.session(t)
		if _, err := billing.Admit(f.ctx, admission(id, false)); err != nil {
			t.Fatalf("api session %d: %v", len(api)+1, err)
		}
		api = append(api, id)
	}
	var rerr *realtime.Error
	if _, err := billing.Admit(f.ctx, admission(f.session(t), false)); !errors.Is(err, realtime.ErrConcurrencyLimit) || !errors.As(err, &rerr) || rerr.Status != 429 {
		t.Fatalf("21st session with one playground live: %v", err)
	}
	// A slot frees: the same user still may not open a second playground session.
	f.end(t, api[0], "client_closed", 0)
	if _, err := billing.Admit(f.ctx, admission(f.session(t), true)); !errors.Is(err, realtime.ErrConcurrencyLimit) {
		t.Fatalf("second playground session for the user: %v", err)
	}
	if _, err := billing.Admit(f.ctx, admission(f.session(t), false)); err != nil {
		t.Fatalf("api session into the freed slot: %v", err)
	}
}
