package appdir

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"
)

type creditFixture struct {
	*Store
	org, owner string
}

func newCreditFixture(t *testing.T) *creditFixture {
	t.Helper()
	ctx := t.Context()
	s := newOrgRolloutTestStore(t)
	const m = "../../../infra/migrations/"
	if err := s.Migrate(ctx, m+"0027_app_artifact_preparation.sql", m+"0103_artifact_preparation_attempts.sql", m+"0104_allocation_weight_progress.sql",
		m+"0028_app_worker_enrollment.sql", m+"0031_allocation_intent.sql", m+"0032_allocation_children.sql", "../../../infra/migrations/0096_model_api_credit.sql", "../../../infra/migrations/0107_compute_billing.sql",
		"../../../infra/migrations/0113_realtime_session_billing.sql", "../../../infra/migrations/0114_unified_credit_floor.sql"); err != nil {
		t.Fatal(err)
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	owner, _, err := s.IssueLocalIdentity(ctx, "credit-owner-"+suffix, "credit-owner-"+suffix+"@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, owner, "credit-org-"+suffix)
	if err != nil {
		t.Fatal(err)
	}
	return &creditFixture{Store: s, org: org.ID, owner: owner}
}

func (f *creditFixture) member(t *testing.T, role string) string {
	t.Helper()
	subject := "credit-" + role + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	token, _, err := f.IssueLocalIdentity(t.Context(), subject, subject+"@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), `INSERT INTO app_org_members (org_id, subject, role) VALUES ($1,$2,$3)`, f.org, subject, role); err != nil {
		t.Fatal(err)
	}
	return token
}

func (f *creditFixture) key(t *testing.T, name string, scopes ...string) string {
	t.Helper()
	key, err := f.IssueOrgServiceKey(t.Context(), f.owner, f.org, name, scopes, 3600)
	if err != nil {
		t.Fatal(err)
	}
	return key.Token
}

func (f *creditFixture) account(t *testing.T) CreditAccount {
	t.Helper()
	a, err := f.CreditAccount(t.Context(), f.owner, f.org)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestPgCreditGrantIsOncePerPayment(t *testing.T) {
	f := newCreditFixture(t)
	ctx := t.Context()
	if a := f.account(t); a.BalanceMicros != 0 || a.MonthlyLimitMicros != nil {
		t.Fatalf("new account %+v", a)
	}
	for i, want := range []bool{true, false} {
		added, err := f.GrantCredit(ctx, f.org, 25_000_000, "stripe:cs_test_1")
		if err != nil || added != want {
			t.Fatalf("grant %d: added=%v err=%v", i, added, err)
		}
	}
	if a := f.account(t); a.BalanceMicros != 25_000_000 {
		t.Fatalf("balance after duplicate grant %+v", a)
	}
	if _, err := f.GrantCredit(ctx, f.org, 0, "stripe:x"); !errors.Is(err, ErrCreditInvalid) {
		t.Fatalf("zero grant: %v", err)
	}
	if _, err := f.GrantCredit(ctx, "org_missing", 1, "stripe:y"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown org: %v", err)
	}
	entries, err := f.CreditEntries(ctx, f.owner, f.org)
	if err != nil || len(entries) != 1 || entries[0].Kind != "credit" || entries[0].Status != "credit_added" || entries[0].Characters != nil {
		t.Fatalf("entries %+v %v", entries, err)
	}
}

func TestPgCreditHoldsChargeOnlyDeliveredRequests(t *testing.T) {
	f := newCreditFixture(t)
	ctx := t.Context()
	if _, err := f.GrantCredit(ctx, f.org, 1_000, "test:seed"); err != nil {
		t.Fatal(err)
	}
	prod := f.key(t, "production", OrgInvokeModels)
	req := CreditRequest{Model: "qwen3-tts", Characters: 40, AmountMicros: 600}

	// An org-wide key names its own organization.
	delivered, err := f.ReserveCredit(ctx, prod, "", req)
	if err != nil {
		t.Fatal(err)
	}
	if delivered.Org != f.org || delivered.ActorLabel != "production" || !delivered.ExpiresAt.After(time.Now()) {
		t.Fatalf("hold %+v", delivered)
	}
	if a := f.account(t); a.HeldMicros != 600 || a.BalanceMicros != 1_000 {
		t.Fatalf("held %+v", a)
	}
	// 400 left: a second 600 request is refused before it runs.
	if _, err := f.ReserveCredit(ctx, prod, "", req); !errors.Is(err, ErrInsufficientCredit) {
		t.Fatalf("overdraw: %v", err)
	}
	if err := f.CommitCreditHold(ctx, delivered, 2500*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	// Settling twice does not charge twice.
	if err := f.CommitCreditHold(ctx, delivered, time.Second); err != nil {
		t.Fatal(err)
	}
	failed, err := f.ReserveCredit(ctx, prod, f.org, CreditRequest{Model: "qwen3-tts", Characters: 10, AmountMicros: 150})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.ReleaseCreditHold(ctx, failed, 300*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	a := f.account(t)
	if a.BalanceMicros != 400 || a.HeldMicros != 0 || a.MonthSpentMicros != 600 || a.MonthRequests != 1 || a.MonthCharacters != 40 {
		t.Fatalf("after settle %+v", a)
	}
	entries, err := f.CreditEntries(ctx, f.owner, f.org)
	if err != nil || len(entries) != 3 {
		t.Fatalf("entries %+v %v", entries, err)
	}
	if e := entries[0]; e.Status != "not_charged" || e.AmountMicros != 0 || *e.Characters != 10 || *e.AudioSeconds != 0.3 {
		t.Fatalf("released entry %+v", e)
	}
	if e := entries[1]; e.Status != "charged" || e.AmountMicros != 600 || e.KeyName != "production" || e.Model != "qwen3-tts" || *e.AudioSeconds != 2.5 {
		t.Fatalf("charged entry %+v", e)
	}
}

func TestPgCreditMonthlyLimitAndPermissions(t *testing.T) {
	f := newCreditFixture(t)
	ctx := t.Context()
	if _, err := f.GrantCredit(ctx, f.org, 10_000, "test:seed"); err != nil {
		t.Fatal(err)
	}
	limit := int64(1_000)
	if a, err := f.SetCreditLimit(ctx, f.owner, f.org, &limit); err != nil || a.MonthlyLimitMicros == nil || *a.MonthlyLimitMicros != 1_000 {
		t.Fatalf("set limit %+v %v", a, err)
	}
	developer := f.member(t, "developer")
	viewer := f.member(t, "viewer")
	hold, err := f.ReserveCredit(ctx, developer, f.org, CreditRequest{Model: "m", Characters: 1, AmountMicros: 800})
	if err != nil {
		t.Fatal(err)
	}
	if hold.ActorLabel != "Console playground" {
		t.Fatalf("label %q", hold.ActorLabel)
	}
	// The held 800 counts against the limit before it is charged.
	if _, err := f.ReserveCredit(ctx, developer, f.org, CreditRequest{Model: "m", Characters: 1, AmountMicros: 300}); !errors.Is(err, ErrSpendLimitReached) {
		t.Fatalf("limit: %v", err)
	}
	if err := f.CommitCreditHold(ctx, hold, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.SetCreditLimit(ctx, f.owner, f.org, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ReserveCredit(ctx, developer, f.org, CreditRequest{Model: "m", Characters: 1, AmountMicros: 300}); err != nil {
		t.Fatalf("after removing the limit: %v", err)
	}

	// Viewers may read credit but neither spend it nor manage it; keys need models:invoke.
	if _, err := f.CreditAccount(ctx, viewer, f.org); err != nil {
		t.Fatalf("viewer read: %v", err)
	}
	if _, err := f.ReserveCredit(ctx, viewer, f.org, CreditRequest{Model: "m", AmountMicros: 1}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("viewer invoke: %v", err)
	}
	if _, err := f.SetCreditLimit(ctx, developer, f.org, &limit); !errors.Is(err, ErrForbidden) {
		t.Fatalf("developer limit: %v", err)
	}
	if err := f.AuthorizeCreditPurchase(ctx, developer, f.org, 5_000_000); !errors.Is(err, ErrForbidden) {
		t.Fatalf("developer purchase: %v", err)
	}
	if err := f.AuthorizeCreditPurchase(ctx, f.owner, f.org, 5_000_000); err != nil {
		t.Fatalf("owner purchase: %v", err)
	}
	reader := f.key(t, "reader", OrgReadApps)
	if _, err := f.ReserveCredit(ctx, reader, "", CreditRequest{Model: "m", AmountMicros: 1}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("key without models:invoke: %v", err)
	}
	// A human session cannot name an organization implicitly, and nobody reaches another tenant.
	if _, err := f.ReserveCredit(ctx, f.owner, "", CreditRequest{Model: "m", AmountMicros: 1}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("implicit org for a human: %v", err)
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	otherOwner, _, err := f.IssueLocalIdentity(ctx, "credit-other-"+suffix, "credit-other-"+suffix+"@example.test")
	if err != nil {
		t.Fatal(err)
	}
	otherOrg, err := f.CreateOrganization(ctx, otherOwner, "credit-other-"+suffix)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.CreditAccount(ctx, otherOwner, f.org); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign read: %v", err)
	}
	prod := f.key(t, "prod", OrgInvokeModels)
	if _, err := f.ReserveCredit(ctx, prod, otherOrg.ID, CreditRequest{Model: "m", AmountMicros: 1}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("key used on another org: %v", err)
	}
	negative := int64(-1)
	if _, err := f.SetCreditLimit(ctx, f.owner, f.org, &negative); !errors.Is(err, ErrCreditInvalid) {
		t.Fatalf("negative limit: %v", err)
	}
}

func TestPgCreditConcurrentHoldsNeverOverspend(t *testing.T) {
	f := newCreditFixture(t)
	ctx := t.Context()
	if _, err := f.GrantCredit(ctx, f.org, 10_000, "test:seed"); err != nil {
		t.Fatal(err)
	}
	key := f.key(t, "load", OrgInvokeModels)
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		granted int
	)
	for range 40 {
		wg.Go(func() {
			hold, err := f.ReserveCredit(ctx, key, "", CreditRequest{Model: "m", Characters: 1, AmountMicros: 1_000})
			if errors.Is(err, ErrInsufficientCredit) {
				return
			}
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			granted++
			mu.Unlock()
			if err := f.CommitCreditHold(ctx, hold, 0); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if a := f.account(t); granted != 10 || a.BalanceMicros != 0 || a.HeldMicros != 0 {
		t.Fatalf("granted %d account %+v", granted, a)
	}
}

func TestPgCreditExpiredHoldIsReleased(t *testing.T) {
	f := newCreditFixture(t)
	ctx := t.Context()
	if _, err := f.GrantCredit(ctx, f.org, 1_000, "test:seed"); err != nil {
		t.Fatal(err)
	}
	key := f.key(t, "crashy", OrgInvokeModels)
	if _, err := f.ReserveCredit(ctx, key, "", CreditRequest{Model: "m", Characters: 5, AmountMicros: 1_000}); err != nil {
		t.Fatal(err)
	}
	// The gateway that took this hold never settles it.
	if _, err := f.pool.Exec(ctx, `UPDATE app_org_credit_holds SET expires_at=clock_timestamp()-interval '1 second' WHERE org_id=$1`, f.org); err != nil {
		t.Fatal(err)
	}
	hold, err := f.ReserveCredit(context.Background(), key, "", CreditRequest{Model: "m", Characters: 5, AmountMicros: 1_000})
	if err != nil {
		t.Fatalf("expired hold still counted: %v", err)
	}
	if hold.AmountMicros != 1_000 {
		t.Fatalf("hold %+v", hold)
	}
	entries, err := f.CreditEntries(ctx, f.owner, f.org)
	if err != nil || len(entries) != 2 || entries[0].Status != "not_charged" {
		t.Fatalf("entries %+v %v", entries, err)
	}
}
