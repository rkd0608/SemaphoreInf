package appdir

import (
	"testing"
	"time"
)

func (f *sessionFixture) ownerSubject(t *testing.T) string {
	t.Helper()
	var subject string
	if err := f.pool.QueryRow(f.ctx, `SELECT subject FROM app_local_human_sessions WHERE token_hash=$1`, hashKey(f.owner)).Scan(&subject); err != nil {
		t.Fatal(err)
	}
	return subject
}

func TestPgRealtimeBillingStatus(t *testing.T) {
	f := newSessionFixture(t)
	if err := f.Migrate(f.ctx, catalogMigrations+"0121_session_billing_payer_reads.sql"); err != nil {
		t.Fatal(err)
	}
	f.grant(t, 5_000_000)
	user := f.ownerSubject(t)

	// A fresh strict org: 30 minutes left, the free playground open, no funnel signals yet.
	got, err := f.RealtimeBillingStatus(f.ctx, f.owner, f.org)
	if err != nil {
		t.Fatal(err)
	}
	if got.PlaygroundSecondsLeftToday == nil || *got.PlaygroundSecondsLeftToday != PlaygroundDailySeconds || !got.FreePlayground.Open ||
		got.FirstPaidAt != nil || got.FirstAPISessionAt != nil || got.SignupCredit == nil || got.SignupCredit.Granted || len(got.ModelMinutes) != 0 {
		t.Fatalf("fresh: %+v", got)
	}

	// Playground use counts down; an API session and its charge show up; the signup credit too.
	f.usePlayground(t, user, 600)
	api := f.session(t)
	f.exec(t, `
INSERT INTO app_session_billing (session_id, payer_org_id, model, revision, purpose, regime, price_micros_per_minute,
  billable_from, charged_seconds, charged_micros)
VALUES ($1,$2,'qwen/qwen3-omni','2026-12-17','api','strict',60000,clock_timestamp(),90,90000)`, api, f.org)
	if added, err := f.GrantSignupCredit(f.ctx, f.org, user); err != nil || !added {
		t.Fatalf("signup credit: %v %v", added, err)
	}
	// The kill switch trips: strict orgs see the playground paused until 00:00 UTC.
	f.exec(t, `INSERT INTO app_free_credit_days (day, spent_micros, tripped_at) VALUES ((clock_timestamp() AT TIME ZONE 'UTC')::date, 1, clock_timestamp())`)
	got, err = f.RealtimeBillingStatus(f.ctx, f.owner, f.org)
	if err != nil {
		t.Fatal(err)
	}
	if *got.PlaygroundSecondsLeftToday != PlaygroundDailySeconds-600 || got.FirstAPISessionAt == nil || !got.SignupCredit.Granted ||
		got.SignupCredit.OrgID != f.org || got.FreePlayground.Open || got.FreePlayground.ReopensAt == nil ||
		!got.FreePlayground.ReopensAt.After(time.Now()) || got.FreePlayground.ReopensAt.Sub(time.Now()) > 24*time.Hour {
		t.Fatalf("used: %+v", got)
	}
	if len(got.ModelMinutes) != 1 || got.ModelMinutes[0].Model != "qwen/qwen3-omni" || got.ModelMinutes[0].Seconds != 90 ||
		got.ModelMinutes[0].Minutes != 1.5 || got.ModelMinutes[0].Micros != 90000 {
		t.Fatalf("minutes: %+v", got.ModelMinutes)
	}

	// A paying org: first_paid_at set; the free limits no longer apply to it.
	f.payingGrant(t, 10_000_000)
	got, err = f.RealtimeBillingStatus(f.ctx, f.owner, f.org)
	if err != nil {
		t.Fatal(err)
	}
	if got.FirstPaidAt == nil || got.PlaygroundSecondsLeftToday != nil || !got.FreePlayground.Open {
		t.Fatalf("paying: %+v", got)
	}

	// Another org's caller learns nothing.
	if _, err := f.RealtimeBillingStatus(f.ctx, "usr_"+string(make([]byte, 64)), f.org); err == nil {
		t.Fatal("read without a credential")
	}
}
