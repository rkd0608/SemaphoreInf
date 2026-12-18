package appdir

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Plan 39 R4 (ADR-151 §11): per-second realtime session billing on the shared ledger, against
// the real PostgreSQL. Prices: $0.06 a minute (60_000 µ$), so one second is 1_000 µ$.

const sessionPrice = int64(60_000)

type sessionFixture struct {
	*computeFixture
	n int
}

func newSessionFixture(t *testing.T) *sessionFixture {
	t.Helper()
	f := &sessionFixture{computeFixture: newComputeFixture(t)}
	f.exec(t, `
INSERT INTO app_members (member_id, kind, epoch, address, renewed_at, expires_at)
VALUES ('gw-r4','gateway',1,'127.0.0.1',clock_timestamp(),clock_timestamp()+interval '1 hour'),
       ('agent-r4','agent',1,'127.0.0.1',clock_timestamp(),clock_timestamp()+interval '1 hour')`)
	f.exec(t, `
INSERT INTO app_replicas (replica_id, app, spec_sha256, agent_id, agent_epoch, endpoint, capacity, held,
  generation, restart_after_session, state)
VALUES ('replica-r4',$1,'spec-a','agent-r4',1,'http://127.0.0.1:9/echo',100,0,1,false,'ready')`, f.app)
	return f
}

// session writes a connected app_sessions row (the gateway's capacity admission) and returns
// its id.
func (f *sessionFixture) session(t *testing.T) string {
	t.Helper()
	f.n++
	id := fmt.Sprintf("ses_r4_%d_%d", time.Now().UnixNano(), f.n)
	f.exec(t, `
INSERT INTO app_sessions (session_id, tenant_id, app, replica_id, generation, gateway_id, gateway_epoch, state, admitted_at, started_at)
VALUES ($1,$2,$3,'replica-r4',1,'gw-r4',1,'connected',clock_timestamp(),clock_timestamp())`, id, f.org, f.app)
	return id
}

func (f *sessionFixture) admission(id string) SessionAdmission {
	return SessionAdmission{SessionID: id, PayerOrgID: f.org, OwnerOrgID: "org_semafore", App: f.app,
		ModelRef: "semafore/voice-preview@2026-12-01", Revision: "2026-12-01", PriceMicrosPerMinute: sessionPrice,
		MaxSessionSeconds: 3600, Purpose: "api"}
}

func (f *sessionFixture) admit(t *testing.T, a SessionAdmission) SessionAccount {
	t.Helper()
	acct, err := f.AdmitSession(f.ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	return acct
}

// end records the release the way the directory does: ended_at, end_reason.
func (f *sessionFixture) end(t *testing.T, id, reason string, after time.Duration) {
	t.Helper()
	f.exec(t, `
UPDATE app_sessions SET state='ended', end_reason=$2,
  ended_at=(SELECT billable_from FROM app_session_billing WHERE session_id=$1)+make_interval(secs=>$3::float8)
WHERE session_id=$1`, id, reason, after.Seconds())
	f.exec(t, `UPDATE app_sessions SET ended_at=clock_timestamp() WHERE session_id=$1 AND ended_at IS NULL`, id)
}

func (f *sessionFixture) start(t *testing.T, id string, ago time.Duration) {
	t.Helper()
	if err := f.StartSession(f.ctx, id, time.Now().Add(-ago)); err != nil {
		t.Fatal(err)
	}
}

type sessionEntry struct {
	ref     string
	seconds int64
	amount  int64
}

func (f *sessionFixture) sessionEntries(t *testing.T, id string) []sessionEntry {
	t.Helper()
	rows, err := f.pool.Query(f.ctx, `
SELECT ref, seconds, amount_micros FROM app_org_credit_entries WHERE kind='session' AND session_id=$1 ORDER BY entry_id`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []sessionEntry
	for rows.Next() {
		var e sessionEntry
		if err := rows.Scan(&e.ref, &e.seconds, &e.amount); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

func (f *sessionFixture) held(t *testing.T) int64 {
	t.Helper()
	var h int64
	if err := f.pool.QueryRow(f.ctx, `SELECT held_micros FROM app_org_credit_accounts WHERE org_id=$1`, f.org).Scan(&h); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestSessionChargeMicrosAndFloor(t *testing.T) {
	cases := []struct {
		seconds, price, want int64
	}{
		{60, 60_000, 60_000},
		{1, 60_000, 1_000},
		{59, 1, 0}, // floor
		{90, 100_000, 150_000},
		{0, 60_000, 0},
		{-5, 60_000, 0},
		{maxSessionSeconds, 1_000_000_000, maxSessionSeconds * 1_000_000_000 / 60},
	}
	for _, c := range cases {
		if got := SessionChargeMicros(c.seconds, c.price); got != c.want {
			t.Errorf("SessionChargeMicros(%d, %d) = %d, want %d", c.seconds, c.price, got, c.want)
		}
	}
	floors := []struct {
		regime      string
		burn, limit int64
		want        int64
	}{
		{RegimeStrict, 10_000_000, 0, 0},
		{RegimeStrict, 0, 5, -5},
		{RegimePaying, 0, 0, -25_000_000},
		{RegimePaying, 1_000_000, 0, -25_000_000},     // 15 min × $1 = $15 < $25
		{RegimePaying, 2_000_000, 0, -30_000_000},     // 15 min × $2 = $30
		{RegimePaying, 2_000_000, 1_000, -30_001_000}, // postpaid room on top
	}
	for _, c := range floors {
		if got := CreditFloor(c.regime, c.burn, c.limit); got != c.want {
			t.Errorf("CreditFloor(%s, %d, %d) = %d, want %d", c.regime, c.burn, c.limit, got, c.want)
		}
	}
}

func TestPgSessionAdmissionRefusesBelowSixtySeconds(t *testing.T) {
	cases := []struct {
		name    string
		paying  bool
		balance int64
		want    error
	}{
		{"strict exactly 60 s", false, sessionPrice, nil},
		{"strict 59 s", false, sessionPrice - 1, ErrInsufficientCredit},
		{"paying 60 s", true, sessionPrice, nil},
		{"paying 59 s", true, sessionPrice - 1, ErrInsufficientCredit},
		{"paying at zero", true, 0, ErrInsufficientCredit},
		{"paying owing", true, -1_000_000, ErrInsufficientCredit},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newSessionFixture(t)
			f.grant(t, 1)
			paid := "NULL"
			if c.paying {
				paid = "clock_timestamp()"
			}
			f.exec(t, `UPDATE app_org_credit_accounts SET balance_micros=$2, first_paid_at=`+paid+` WHERE org_id=$1`, f.org, c.balance)
			id := f.session(t)
			_, err := f.AdmitSession(f.ctx, f.admission(id))
			if !errors.Is(err, c.want) {
				t.Fatalf("AdmitSession = %v, want %v", err, c.want)
			}
			var rows int
			if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM app_session_billing WHERE session_id=$1`, id).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if (c.want == nil) != (rows == 1) {
				t.Fatalf("billing rows %d after %v", rows, err)
			}
		})
	}
}

func TestPgSessionStrictHoldIsTheSmallestCap(t *testing.T) {
	cases := []struct {
		name               string
		balance            int64
		maxSeconds         int64
		maxSpend, wantHold int64
	}{
		{"available", 500_000, 3600, 0, 500_000},
		{"session length", 10_000_000, 600, 0, 600_000},
		{"spend cap", 10_000_000, 3600, 120_000, 120_000},
		{"no session limit", 700_000, 0, 0, 700_000},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newSessionFixture(t)
			f.grant(t, c.balance)
			a := f.admission(f.session(t))
			a.MaxSessionSeconds, a.MaxSpendMicros = c.maxSeconds, c.maxSpend
			acct := f.admit(t, a)
			if acct.Regime != RegimeStrict || acct.HoldRemainingMicros != c.wantHold || f.held(t) != c.wantHold || acct.FloorMicros != 0 {
				t.Fatalf("account %+v held %d, want hold %d", acct, f.held(t), c.wantHold)
			}
			// A retried admission returns the same state and places no second hold.
			if again := f.admit(t, a); again.HoldRemainingMicros != c.wantHold || f.held(t) != c.wantHold {
				t.Fatalf("retry %+v held %d", again, f.held(t))
			}
		})
	}
}

func TestPgSessionAccrualIsCumulativeAndIdempotent(t *testing.T) {
	f := newSessionFixture(t)
	f.payingGrant(t, 10_000_000)
	id := f.session(t)
	acct := f.admit(t, f.admission(id))
	if acct.Regime != RegimePaying || acct.HoldRemainingMicros != 0 || f.held(t) != 0 {
		t.Fatalf("paying admission placed a hold: %+v held %d", acct, f.held(t))
	}
	f.start(t, id, 0)
	steps := []struct {
		cum         int64
		wantCharged int64
	}{
		{60, 60_000},
		{60, 60_000}, // a retry is a no-op
		{120, 120_000},
		{90, 120_000}, // a stale, out-of-order accrual charges nothing
		{181, 181_000},
	}
	for _, s := range steps {
		acct, err := f.AccrueSession(f.ctx, id, s.cum)
		if err != nil {
			t.Fatal(err)
		}
		if acct.ChargedMicros != s.wantCharged || acct.BalanceMicros != 10_000_000-s.wantCharged {
			t.Fatalf("after cum %d: %+v, want charged %d", s.cum, acct, s.wantCharged)
		}
		if acct.BurnMicrosPerMinute != sessionPrice || acct.FloorMicros != -25_000_000 {
			t.Fatalf("burn/floor %+v", acct)
		}
	}
	// Four gateways retrying the same accrual at once charge it once.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := f.AccrueSession(context.Background(), id, 240); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	entries := f.sessionEntries(t, id)
	want := []sessionEntry{
		{"session:" + id + ":60", 60, 60_000},
		{"session:" + id + ":120", 60, 60_000},
		{"session:" + id + ":181", 61, 61_000},
		{"session:" + id + ":240", 59, 59_000},
	}
	if fmt.Sprint(entries) != fmt.Sprint(want) {
		t.Fatalf("entries\n%v\nwant\n%v", entries, want)
	}
	// Settlement from the record: ended 250.7 s after billable_from → 250 s.
	f.end(t, id, "client_closed", 250700*time.Millisecond)
	acct, err := f.SettleSession(f.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if acct.ChargedMicros != 250_000 || f.balance(t) != 10_000_000-250_000 || acct.BurnMicrosPerMinute != 0 {
		t.Fatalf("settled %+v balance %d", acct, f.balance(t))
	}
	if again, err := f.SettleSession(f.ctx, id); err != nil || again.ChargedMicros != 250_000 || f.balance(t) != 9_750_000 {
		t.Fatalf("second settlement %+v %v balance %d", again, err, f.balance(t))
	}
	if _, err := f.AccrueSession(f.ctx, id, 400); err != nil || f.balance(t) != 9_750_000 {
		t.Fatalf("accrual after settlement charged: %v balance %d", err, f.balance(t))
	}
	if rev, err := f.SessionRevenueMicros(f.ctx, "semafore/voice-preview", "2026-12-01", time.Now().Add(-time.Hour)); err != nil || rev != 250_000 {
		t.Fatalf("revenue %d %v", rev, err)
	}
}

// The final charge is the same whether the gateway settles or, after losing the gateway, the
// directory does; and it is made once even when both race.
func TestPgSessionSettlementIsIdenticalFromGatewayOrDirectory(t *testing.T) {
	charged := map[string]int64{}
	for _, by := range []string{"gateway", "directory", "both"} {
		t.Run(by, func(t *testing.T) {
			f := newSessionFixture(t)
			f.payingGrant(t, 10_000_000)
			id := f.session(t)
			f.admit(t, f.admission(id))
			f.start(t, id, 0)
			if _, err := f.AccrueSession(f.ctx, id, 60); err != nil {
				t.Fatal(err)
			}
			// The gateway is lost at 95.4 s: the record ends at the last moment vouched for.
			f.end(t, id, "gateway_lost", 95400*time.Millisecond)
			var wg sync.WaitGroup
			var settledByDirectory atomic.Int64
			if by == "gateway" || by == "both" {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if _, err := f.SettleSession(context.Background(), id); err != nil {
						t.Error(err)
					}
				}()
			}
			if by == "directory" || by == "both" {
				wg.Add(1)
				go func() {
					defer wg.Done()
					n, err := f.SettleEndedSessions(context.Background())
					if err != nil {
						t.Error(err)
					}
					settledByDirectory.Add(int64(n))
				}()
			}
			wg.Wait()
			entries := f.sessionEntries(t, id)
			if len(entries) != 2 || entries[1].ref != "session:"+id+":end" || entries[1].seconds != 35 {
				t.Fatalf("entries %+v", entries)
			}
			charged[by] = 10_000_000 - f.balance(t)
			if by == "directory" && settledByDirectory.Load() != 1 {
				t.Fatalf("directory settled %d", settledByDirectory.Load())
			}
			if n, err := f.SettleEndedSessions(f.ctx); err != nil || n != 0 {
				t.Fatalf("a settled session was settled again: %d %v", n, err)
			}
		})
	}
	if charged["gateway"] != 95_000 || charged["directory"] != 95_000 || charged["both"] != 95_000 {
		t.Fatalf("charges differ: %v", charged)
	}
}

func TestPgSessionNotChargedBeforeStartOrWhenUnjoined(t *testing.T) {
	f := newSessionFixture(t)
	f.grant(t, 1_000_000)
	// Never started (no first upstream frame): nothing charged, the hold returns in full.
	never := f.session(t)
	f.admit(t, f.admission(never))
	if _, err := f.SettleSession(f.ctx, never); !errors.Is(err, ErrSessionNotReleased) {
		t.Fatalf("settling a live session: %v", err)
	}
	f.end(t, never, "upstream_failed", 0)
	if _, err := f.SettleSession(f.ctx, never); err != nil {
		t.Fatal(err)
	}
	// Started but ended unjoined: not charged either.
	unjoined := f.session(t)
	f.admit(t, f.admission(unjoined))
	f.start(t, unjoined, 30*time.Second)
	f.end(t, unjoined, "unjoined", 30*time.Second)
	if _, err := f.SettleSession(f.ctx, unjoined); err != nil {
		t.Fatal(err)
	}
	if f.balance(t) != 1_000_000 || f.held(t) != 0 || len(f.sessionEntries(t, never))+len(f.sessionEntries(t, unjoined)) != 0 {
		t.Fatalf("balance %d held %d", f.balance(t), f.held(t))
	}
}

// A strict payer is charged exactly up to its hold, never below zero, and the hold remainder
// returns only at settlement: an expired Model API hold sweep never releases it free.
func TestPgSessionStrictStopsAtHoldExhaustion(t *testing.T) {
	f := newSessionFixture(t)
	f.grant(t, 150_000) // 150 s of this model
	id := f.session(t)
	acct := f.admit(t, f.admission(id))
	if acct.HoldRemainingMicros != 150_000 {
		t.Fatalf("hold %+v", acct)
	}
	f.start(t, id, 0)
	acct, err := f.AccrueSession(f.ctx, id, 120)
	if err != nil {
		t.Fatal(err)
	}
	if acct.HoldRemainingMicros != 30_000 || acct.BalanceMicros != 30_000 {
		t.Fatalf("after 120 s %+v", acct)
	}
	// Model API requests cannot spend the session's hold.
	key := f.costKey(t)
	if _, err := f.ReserveCredit(f.ctx, key, "", CreditRequest{Model: "m", AmountMicros: 1}); !errors.Is(err, ErrInsufficientCredit) {
		t.Fatalf("Model API hold took the session's credit: %v", err)
	}
	f.exec(t, `UPDATE app_org_credit_holds SET expires_at=clock_timestamp() WHERE org_id=$1`, f.org)
	if _, err := f.ReserveCredit(f.ctx, key, "", CreditRequest{Model: "m", AmountMicros: 0}); err != nil {
		t.Fatal(err)
	}
	if f.held(t) != 30_000 {
		t.Fatalf("expired-hold sweep released the session hold: held %d", f.held(t))
	}
	// The gateway closes at hold exhaustion (150 s); a late close at 158 s is charged no more.
	f.end(t, id, "insufficient_credit", 158*time.Second)
	acct, err = f.SettleSession(f.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if acct.ChargedMicros != 150_000 || f.balance(t) != 0 || f.held(t) != 0 {
		t.Fatalf("strict settlement %+v balance %d held %d", acct, f.balance(t), f.held(t))
	}
}

func TestPgSessionSpendCapsAndMonthlyLimit(t *testing.T) {
	f := newSessionFixture(t)
	f.payingGrant(t, 10_000_000)
	a := f.admission(f.session(t))
	a.MaxSpendMicros = 100_000
	f.admit(t, a)
	f.start(t, a.SessionID, 0)
	acct, err := f.AccrueSession(f.ctx, a.SessionID, 300)
	if err != nil || acct.ChargedMicros != 100_000 {
		t.Fatalf("spend cap: %+v %v", acct, err)
	}
	// The monthly limit counts session charges.
	limit := int64(100_000)
	if _, err := f.SetCreditLimit(f.ctx, f.owner, f.org, &limit); err != nil {
		t.Fatal(err)
	}
	account, err := f.CreditAccount(f.ctx, f.owner, f.org)
	if err != nil || account.MonthSpentMicros != 100_000 {
		t.Fatalf("month spend %+v %v", account, err)
	}
	if _, err := f.AdmitSession(f.ctx, f.admission(f.session(t))); !errors.Is(err, ErrSpendLimitReached) {
		t.Fatalf("admission at the monthly limit: %v", err)
	}
}

func TestPgSessionPayerAndPlaygroundCaps(t *testing.T) {
	f := newSessionFixture(t)
	f.payingGrant(t, 100_000_000)
	var ids []string
	for range SessionConcurrencyDefault {
		id := f.session(t)
		f.admit(t, f.admission(id))
		ids = append(ids, id)
	}
	if _, err := f.AdmitSession(f.ctx, f.admission(f.session(t))); !errors.Is(err, ErrConcurrencyLimit) {
		t.Fatalf("21st session: %v", err)
	}
	// A released session frees its slot even before it is settled.
	f.end(t, ids[0], "client_closed", 0)
	f.admit(t, f.admission(f.session(t)))
	// One live playground session per user.
	pg := f.admission(f.session(t))
	pg.Purpose, pg.PlaygroundUserID, pg.ConcurrencyLimit = PurposePlayground, f.owner, 100
	f.admit(t, pg)
	pg2 := f.admission(f.session(t))
	pg2.Purpose, pg2.PlaygroundUserID, pg2.ConcurrencyLimit = PurposePlayground, f.owner, 100
	if _, err := f.AdmitSession(f.ctx, pg2); !errors.Is(err, ErrConcurrencyLimit) {
		t.Fatalf("second playground session: %v", err)
	}
}

// Paying a first top-up makes the organization paying at once, sessions already running too.
func TestPgSessionFirstPaidTopUpMakesThePayerPaying(t *testing.T) {
	f := newSessionFixture(t)
	f.grant(t, 120_000) // free credit: strict, hold 120 s
	id := f.session(t)
	f.admit(t, f.admission(id))
	f.start(t, id, 0)
	f.payingGrant(t, 1_000_000)
	acct, err := f.AccrueSession(f.ctx, id, 180)
	if err != nil {
		t.Fatal(err)
	}
	// The hold is spent first, then the paying balance: 180 s charged in full.
	if acct.Regime != RegimePaying || acct.ChargedMicros != 180_000 || acct.HoldRemainingMicros != 0 || f.held(t) != 0 {
		t.Fatalf("after top-up %+v held %d", acct, f.held(t))
	}
	var first *time.Time
	if err := f.pool.QueryRow(f.ctx, `SELECT first_paid_at FROM app_org_credit_accounts WHERE org_id=$1`, f.org).Scan(&first); err != nil || first == nil {
		t.Fatalf("first_paid_at %v %v", first, err)
	}
}

// The gateway's cut-off rule (ADR-151 §11.4) on the accrual reply bounds a paying org's
// overshoot past its floor to the seconds between an accrual and the close.
func TestPgSessionPayingCutOffBoundsTheOvershoot(t *testing.T) {
	f := newSessionFixture(t)
	f.payingGrant(t, 1_000_000)
	// 10 sessions at $1 a minute: burn $10/min, floor −max($25, $150) = −$150.
	const price = int64(1_000_000)
	var ids []string
	for range 10 {
		a := f.admission(f.session(t))
		a.PriceMicrosPerMinute, a.MaxSessionSeconds = price, 0
		f.admit(t, a)
		f.start(t, a.SessionID, 0)
		ids = append(ids, a.SessionID)
	}
	open := map[string]bool{}
	for _, id := range ids {
		open[id] = true
	}
	closedAt := map[string]int64{}
	var warnedAt int64 = -1
	for minute := int64(1); len(open) > 0 && minute < 60; minute++ {
		for _, id := range ids {
			if !open[id] {
				continue
			}
			acct, err := f.AccrueSession(f.ctx, id, minute*60)
			if err != nil {
				t.Fatal(err)
			}
			room := acct.BalanceMicros - acct.FloorMicros
			if warnedAt < 0 && room < 5*acct.BurnMicrosPerMinute {
				warnedAt = minute
			}
			// Gateway: close when the floor would be reached before the next accrual + 10 s;
			// it closes at the time to the floor, at least 10 s later.
			if room <= acct.BurnMicrosPerMinute*70/60 {
				left := max(room*60/max(acct.BurnMicrosPerMinute, 1), 10)
				closedAt[id] = minute*60 + left
				delete(open, id)
			}
		}
	}
	for _, id := range ids {
		f.end(t, id, "insufficient_credit", time.Duration(closedAt[id])*time.Second)
	}
	if _, err := f.SettleEndedSessions(f.ctx); err != nil {
		t.Fatal(err)
	}
	floor := CreditFloor(RegimePaying, 10*price, 0)
	// Bound: every session's last close adds at most 70 s past the floor check.
	if b := f.balance(t); b < floor-10*price*70/60 || b > floor+10*price*70/60 {
		t.Fatalf("balance %d against floor %d", b, floor)
	}
	if warnedAt < 0 {
		t.Fatal("never warned before the cut-off")
	}
	t.Logf("balance %d floor %d warned at minute %d", f.balance(t), floor, warnedAt)
}

// $5 once per verified user, across every organization, even when two orgs race.
func TestPgSignupCreditOncePerUser(t *testing.T) {
	f := newSessionFixture(t)
	other, err := f.CreateOrganization(f.ctx, f.owner, "r4-second-"+strconv.FormatInt(time.Now().UnixNano(), 36))
	if err != nil {
		t.Fatal(err)
	}
	var subject string
	if err := f.pool.QueryRow(f.ctx, `SELECT subject FROM app_org_members WHERE org_id=$1`, f.org).Scan(&subject); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var added atomic.Int64
	for _, org := range []string{f.org, other.ID, f.org, other.ID} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := f.GrantSignupCredit(context.Background(), org, subject)
			if err != nil {
				t.Error(err)
			}
			if ok {
				added.Add(1)
			}
		}()
	}
	wg.Wait()
	var total int64
	if err := f.pool.QueryRow(f.ctx, `SELECT COALESCE(sum(balance_micros),0)::bigint FROM app_org_credit_accounts WHERE org_id IN ($1,$2)`, f.org, other.ID).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if added.Load() != 1 || total != SignupCreditMicros {
		t.Fatalf("added %d total %d", added.Load(), total)
	}
	// Signup credit leaves the organization strict, and cannot come in through GrantCredit.
	if _, err := f.GrantCredit(f.ctx, f.org, 1, "promo:signup:someone"); !errors.Is(err, ErrCreditInvalid) {
		t.Fatalf("signup ref through GrantCredit: %v", err)
	}
	if _, err := f.GrantSignupCredit(f.ctx, f.org, "not-a-member"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("non-member signup: %v", err)
	}
	account, err := f.CreditAccount(f.ctx, f.owner, f.org)
	if err != nil || (account.BalanceMicros > 0 && account.Regime != RegimeStrict) {
		t.Fatalf("account %+v %v", account, err)
	}
}

// Sessions and GPU compute share one floor: session burn widens it and a session accrual that
// takes the org to the floor suspends its billed GPU apps.
func TestPgSessionAndComputeShareOneFloor(t *testing.T) {
	f := newSessionFixture(t)
	f.payingGrant(t, 3_000_000)
	f.enable(t, time.Hour)
	f.gpuWorker(t, "alloc-r4-shared", computeGPUType, 2, 2*time.Second, 0, false)
	a := f.admission(f.session(t))
	a.PriceMicrosPerMinute, a.MaxSessionSeconds = 2_000_000, 0
	acct := f.admit(t, a)
	// $2/min session + $0.10/min compute: floor −max($25, 15 × $2.10) = −$31.50.
	if acct.FloorMicros != -31_500_000 {
		t.Fatalf("shared floor %+v", acct)
	}
	f.start(t, a.SessionID, 0)
	acct, err := f.AccrueSession(f.ctx, a.SessionID, 17*60) // $34: $3 − $34 is within 70 s of −$31.50
	if err != nil {
		t.Fatal(err)
	}
	var mode string
	if err := f.pool.QueryRow(f.ctx, `SELECT admission_mode FROM app_org_revision_state WHERE org_id=$1 AND app=$2`, f.org, f.app).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "suspended" {
		t.Fatalf("a session accrual at the floor left GPU apps running: %+v mode %q", acct, mode)
	}
}
