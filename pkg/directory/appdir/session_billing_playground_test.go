package appdir

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/realtime"
)

// Plan 39 §9a free playground limits, and the review's concurrency and invariant cases.

func (f *sessionFixture) playground(t *testing.T, user string) SessionAdmission {
	t.Helper()
	a := f.admission(f.session(t))
	a.Purpose, a.PlaygroundUserID, a.MaxSessionSeconds = PurposePlayground, user, 300
	return a
}

// usePlayground records a settled playground session of the user, `seconds` long, today.
func (f *sessionFixture) usePlayground(t *testing.T, user string, seconds int64) {
	t.Helper()
	id := f.session(t)
	f.exec(t, `
INSERT INTO app_session_billing (session_id, payer_org_id, purpose, playground_user_id, regime, price_micros_per_minute,
  billable_from, connected_seconds, settled_at)
VALUES ($1,$2,'playground',$3,'strict',60000,clock_timestamp()-make_interval(secs=>$4::float8),$4,clock_timestamp())`,
		id, f.org, user, seconds)
	f.exec(t, `UPDATE app_sessions SET state='ended', ended_at=clock_timestamp() WHERE session_id=$1`, id)
}

func TestPgPlaygroundDailyMinutesForStrictUsers(t *testing.T) {
	cases := []struct {
		name     string
		used     int64
		wantHold int64
		wantErr  error
	}{
		{"fresh: the 5-minute session cap binds", 0, 300_000, nil},
		{"29 minutes used: one minute left", 29 * 60, 60_000, nil},
		{"30 minutes used: refused", 30 * 60, 0, ErrPlaygroundDailyLimit},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newSessionFixture(t)
			f.grant(t, 5_000_000)
			if c.used > 0 {
				f.usePlayground(t, "user-daily", c.used)
			}
			acct, err := f.AdmitSession(f.ctx, f.playground(t, "user-daily"))
			if !errors.Is(err, c.wantErr) {
				t.Fatalf("admit = %v, want %v", err, c.wantErr)
			}
			if c.wantErr != nil {
				var rerr *realtime.Error
				if !errors.As(realtimeError(err), &rerr) || rerr.Status != http.StatusTooManyRequests || rerr.RetryAfter <= 0 || rerr.RetryAfter > 24*time.Hour {
					t.Fatalf("refusal %+v", rerr)
				}
				return
			}
			if acct.HoldRemainingMicros != c.wantHold {
				t.Fatalf("hold %d, want %d", acct.HoldRemainingMicros, c.wantHold)
			}
		})
	}
	// A paying user's playground has no daily minutes.
	f := newSessionFixture(t)
	f.payingGrant(t, 5_000_000)
	f.usePlayground(t, "user-paying", 40*60)
	if _, err := f.AdmitSession(f.ctx, f.playground(t, "user-paying")); err != nil {
		t.Fatalf("paying playground: %v", err)
	}
}

func TestPgFreeCreditCeilingClosesTheStrictPlayground(t *testing.T) {
	f := newSessionFixture(t)
	if err := f.SetFreeCreditDailyCeiling(f.ctx, 100_000); err != nil {
		t.Fatal(err)
	}
	if c, err := f.FreeCreditDailyCeiling(f.ctx); err != nil || c != 100_000 {
		t.Fatalf("ceiling %d %v", c, err)
	}
	f.grant(t, 5_000_000)
	a := f.playground(t, "user-ceiling")
	f.admit(t, a)
	f.start(t, a.SessionID, 0)
	if _, err := f.AccrueSession(f.ctx, a.SessionID, 120); err != nil { // $0.12 of free credit
		t.Fatal(err)
	}
	var tripped int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM app_events WHERE kind=$1`, freeCeilingTrippedKind).Scan(&tripped); err != nil || tripped != 1 {
		t.Fatalf("alerts %d %v", tripped, err)
	}
	// A second strict charge on the same day writes no second alert.
	if _, err := f.AccrueSession(f.ctx, a.SessionID, 180); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM app_events WHERE kind=$1`, freeCeilingTrippedKind).Scan(&tripped); err != nil || tripped != 1 {
		t.Fatalf("alerts after a second charge %d %v", tripped, err)
	}
	f.end(t, a.SessionID, "client_closed", 180*time.Second)
	if _, err := f.SettleSession(f.ctx, a.SessionID); err != nil {
		t.Fatal(err)
	}
	// New strict playground sessions are refused; strict API sessions are not.
	if _, err := f.AdmitSession(f.ctx, f.playground(t, "user-ceiling-2")); !errors.Is(err, ErrFreePlaygroundClosed) {
		t.Fatalf("strict playground after the ceiling: %v", err)
	}
	if _, err := f.AdmitSession(f.ctx, f.admission(f.session(t))); err != nil {
		t.Fatalf("strict API session: %v", err)
	}
	// Paying organizations are never affected, and paying spend never counts.
	f.payingGrant(t, 5_000_000)
	if _, err := f.AdmitSession(f.ctx, f.playground(t, "user-ceiling-3")); err != nil {
		t.Fatalf("paying playground after the ceiling: %v", err)
	}
	// An operator who raises the ceiling and reopens it lets strict playgrounds in again.
	f2 := newSessionFixture(t)
	f2.grant(t, 5_000_000)
	if err := f2.SetFreeCreditDailyCeiling(f2.ctx, DefaultFreeCreditDailyCeiling); err != nil {
		t.Fatal(err)
	}
	if err := f2.ReopenFreePlayground(f2.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f2.AdmitSession(f2.ctx, f2.playground(t, "user-reopened")); err != nil {
		t.Fatalf("after reopening: %v", err)
	}
}

// Strict admissions racing for the last credit: exactly one hold, never more than the balance.
func TestPgSessionConcurrentStrictAdmissionsNeverOverHold(t *testing.T) {
	f := newSessionFixture(t)
	f.grant(t, 100_000) // one session's worth: the hold takes it all
	var ids []string
	for range 6 {
		ids = append(ids, f.session(t))
	}
	var ok atomic.Int64
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a := f.admission(id)
			a.MaxSessionSeconds = 0
			_, err := f.AdmitSession(context.Background(), a)
			switch {
			case err == nil:
				ok.Add(1)
			case !errors.Is(err, ErrInsufficientCredit):
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 1 || f.held(t) != 100_000 {
		t.Fatalf("admitted %d held %d", ok.Load(), f.held(t))
	}
}

// held_micros always equals the session holds plus the Model API holds, through interleaved
// admissions, accruals, Model API reservations and settlements.
func TestPgSessionHeldEqualsTheSumOfHolds(t *testing.T) {
	f := newSessionFixture(t)
	f.grant(t, 3_000_000)
	key := f.costKey(t)
	check := func(step string) {
		t.Helper()
		var sessions, models int64
		if err := f.pool.QueryRow(f.ctx, `SELECT COALESCE(sum(hold_micros),0)::bigint FROM app_session_billing WHERE payer_org_id=$1`, f.org).Scan(&sessions); err != nil {
			t.Fatal(err)
		}
		if err := f.pool.QueryRow(f.ctx, `SELECT COALESCE(sum(amount_micros),0)::bigint FROM app_org_credit_holds WHERE org_id=$1`, f.org).Scan(&models); err != nil {
			t.Fatal(err)
		}
		if got := f.held(t); got != sessions+models {
			t.Fatalf("%s: held %d, holds %d + %d", step, got, sessions, models)
		}
	}
	var ids []string
	for range 3 {
		a := f.admission(f.session(t))
		a.MaxSessionSeconds = 600
		f.admit(t, a)
		f.start(t, a.SessionID, 0)
		ids = append(ids, a.SessionID)
	}
	check("admitted")
	hold, err := f.ReserveCredit(f.ctx, key, "", CreditRequest{Model: "m", AmountMicros: 50_000})
	if err != nil {
		t.Fatal(err)
	}
	check("model hold")
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := f.AccrueSession(context.Background(), id, int64(60*(i+1))); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	check("accrued")
	if err := f.CommitCreditHold(f.ctx, hold, 0); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		f.end(t, id, "client_closed", 200*time.Second)
	}
	if _, err := f.SettleEndedSessions(f.ctx); err != nil {
		t.Fatal(err)
	}
	check("settled")
	if f.held(t) != 0 || f.balance(t) != 3_000_000-3*200_000-50_000 {
		t.Fatalf("held %d balance %d", f.held(t), f.balance(t))
	}
}

// The monthly limit binds mid-session too: the floor rises to it, for the gateway's cut-off.
func TestPgSessionMonthlyLimitRaisesTheFloor(t *testing.T) {
	f := newSessionFixture(t)
	f.payingGrant(t, 10_000_000)
	limit := int64(1_000_000)
	if _, err := f.SetCreditLimit(f.ctx, f.owner, f.org, &limit); err != nil {
		t.Fatal(err)
	}
	a := f.admission(f.session(t))
	acct := f.admit(t, a)
	if acct.FloorMicros != 9_000_000 {
		t.Fatalf("floor at admission %+v, want the balance less the $1 limit", acct)
	}
	f.start(t, a.SessionID, 0)
	acct, err := f.AccrueSession(f.ctx, a.SessionID, 600) // $0.60 spent
	if err != nil {
		t.Fatal(err)
	}
	if room := acct.BalanceMicros - acct.FloorMicros; room != 400_000 || acct.FloorMicros != 9_000_000 {
		t.Fatalf("after $0.60: %+v room %d", acct, room)
	}
	// A strict payer's hold is capped by what the limit leaves.
	g := newSessionFixture(t)
	g.grant(t, 10_000_000)
	small := int64(200_000)
	if _, err := g.SetCreditLimit(g.ctx, g.owner, g.org, &small); err != nil {
		t.Fatal(err)
	}
	if acct := g.admit(t, g.admission(g.session(t))); acct.HoldRemainingMicros != 200_000 {
		t.Fatalf("strict hold under a limit %+v", acct)
	}
}

func TestPgSessionAdmissionRetryChecksThePayerAndSessionID(t *testing.T) {
	f := newSessionFixture(t)
	f.payingGrant(t, 10_000_000)
	a := f.admission(f.session(t))
	f.admit(t, a)
	other, err := f.CreateOrganization(f.ctx, f.owner, "r4-other-payer-"+a.SessionID[len(a.SessionID)-6:])
	if err != nil {
		t.Fatal(err)
	}
	b := a
	b.PayerOrgID = other.ID
	if _, err := f.AdmitSession(f.ctx, b); !errors.Is(err, ErrCreditInvalid) {
		t.Fatalf("re-admission under another payer: %v", err)
	}
	c := f.admission("ses:with:colons")
	if _, err := f.AdmitSession(f.ctx, c); !errors.Is(err, ErrCreditInvalid) {
		t.Fatalf("ref-ambiguous session id: %v", err)
	}
}
