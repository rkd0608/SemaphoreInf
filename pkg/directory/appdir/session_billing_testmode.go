package appdir

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/semaphoreinf/platform/pkg/realtime"
)

// Test mode (Plan 39 §9a): sessions opened with test keys are never charged. The gateway bills
// them through TestModeBilling, a fake ledger with the same rules as the real one (regimes, the
// 60 s admission check, strict holds, the floor, the payer cap) on its own tables
// (app_test_ledger_*), which never touch a real balance or ledger entry. SDK and CI tests set a
// scenario with SetTestLedger and walk it deterministically with AdvanceTestClock: low credit,
// the floor and the cut-off arrive in the accrual replies exactly as they would live.
//
// The fake clock is an offset per test organization. A session records the offset at its
// start, so advancing the clock ages the sessions already running by exactly that much.

// TestModeBilling is the fake-ledger realtime.SessionBilling for test keys.
type TestModeBilling struct {
	store *Store
}

var _ realtime.SessionBilling = TestModeBilling{}

// TestModeBilling returns the store's fake-ledger realtime.SessionBilling.
func (s *Store) TestModeBilling() TestModeBilling { return TestModeBilling{store: s} }

// maxTestClockAdvance bounds one clock step.
const maxTestClockAdvance = 31 * 24 * time.Hour

// SetTestLedger sets a test organization's fake account: its regime and balance. Sessions
// already running keep their holds.
func (s *Store) SetTestLedger(ctx context.Context, org, regime string, balanceMicros int64) error {
	if org == "" || (regime != RegimePaying && regime != RegimeStrict) || balanceMicros < -MaxCreditMicros || balanceMicros > MaxCreditMicros {
		return ErrCreditInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	_, err := s.pool.Exec(ctx, `
INSERT INTO app_test_ledger_accounts (org_id, regime, balance_micros) VALUES ($1,$2,$3)
ON CONFLICT (org_id) DO UPDATE SET regime=EXCLUDED.regime, balance_micros=EXCLUDED.balance_micros, updated_at=clock_timestamp()`,
		org, regime, balanceMicros)
	if err != nil && isForeignKeyViolation(err) {
		return ErrNotFound
	}
	return err
}

// AdvanceTestClock moves a test organization's fake clock forward by d and accrues every one of
// its running test sessions to the new time. It returns each session's account, as the gateway
// would see it on its next accrual.
func (s *Store) AdvanceTestClock(ctx context.Context, org string, d time.Duration) (map[string]realtime.Account, error) {
	if org == "" || d <= 0 || d > maxTestClockAdvance {
		return nil, ErrCreditInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	out := map[string]realtime.Account{}
	err := s.testTx(ctx, org, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE app_test_ledger_accounts SET clock_offset_ms=clock_offset_ms+$2 WHERE org_id=$1`, org, d.Milliseconds()); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
SELECT t.session_id, GREATEST(EXTRACT(epoch FROM clock_timestamp()-t.billable_from), 0)::bigint
FROM app_test_ledger_sessions t JOIN app_sessions s ON s.session_id=t.session_id
WHERE t.org_id=$1 AND t.settled_at IS NULL AND t.billable_from IS NOT NULL AND s.state<>'ended'
ORDER BY t.session_id`, org)
		if err != nil {
			return err
		}
		type live struct {
			id      string
			elapsed int64
		}
		var sessions []live
		for rows.Next() {
			var l live
			if err := rows.Scan(&l.id, &l.elapsed); err != nil {
				rows.Close()
				return err
			}
			sessions = append(sessions, l)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, l := range sessions {
			acct, err := testCharge(ctx, tx, l.id, l.elapsed, false)
			if err != nil {
				return err
			}
			out[l.id] = acct
		}
		return nil
	})
	return out, err
}

// Admit implements realtime.SessionBilling on the fake ledger.
func (b TestModeBilling) Admit(ctx context.Context, a realtime.BillingAdmission) (realtime.Account, error) {
	adm := SessionAdmission{SessionID: a.SessionID, PayerOrgID: a.PayerOrgID, PriceMicrosPerMinute: a.PriceMicrosPerMinute,
		MaxSessionSeconds: int64(a.MaxSessionSeconds), MaxSpendMicros: a.MaxSpendMicros, Purpose: string(a.Purpose),
		PlaygroundUserID: a.PlaygroundUserID}
	if err := validSessionAdmission(adm); err != nil {
		return realtime.Account{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	var out realtime.Account
	err := b.store.testTx(ctx, a.PayerOrgID, func(tx pgx.Tx) error {
		var org string
		err := tx.QueryRow(ctx, `SELECT org_id FROM app_test_ledger_sessions WHERE session_id=$1`, a.SessionID).Scan(&org)
		switch {
		case err == nil && org != a.PayerOrgID:
			return ErrCreditInvalid
		case err == nil:
			out, err = testAccount(ctx, tx, a.SessionID)
			return err
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		var regime string
		var balance, held int64
		if err := tx.QueryRow(ctx, `SELECT regime, balance_micros, held_micros FROM app_test_ledger_accounts WHERE org_id=$1`, a.PayerOrgID).
			Scan(&regime, &balance, &held); err != nil {
			return err
		}
		available := balance - held
		if available < a.PriceMicrosPerMinute {
			return realtime.ErrInsufficientCredit
		}
		var live int
		if err := tx.QueryRow(ctx, `
SELECT count(*) FROM app_test_ledger_sessions t JOIN app_sessions s ON s.session_id=t.session_id
WHERE t.org_id=$1 AND t.settled_at IS NULL AND s.state<>'ended'`, a.PayerOrgID).Scan(&live); err != nil {
			return err
		}
		if live >= SessionConcurrencyDefault {
			return realtime.ErrConcurrencyLimit
		}
		var hold int64
		if regime == RegimeStrict {
			hold = available
			if a.MaxSessionSeconds > 0 {
				hold = min(hold, SessionChargeMicros(int64(a.MaxSessionSeconds), a.PriceMicrosPerMinute))
			}
			if a.MaxSpendMicros > 0 {
				hold = min(hold, a.MaxSpendMicros)
			}
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO app_test_ledger_sessions (session_id, org_id, price_micros_per_minute, max_spend_micros, hold_micros)
VALUES ($1,$2,$3,$4,$5)`, a.SessionID, a.PayerOrgID, a.PriceMicrosPerMinute, a.MaxSpendMicros, hold); err != nil {
			if isForeignKeyViolation(err) {
				return ErrNotFound
			}
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE app_test_ledger_accounts SET held_micros=held_micros+$2 WHERE org_id=$1`, a.PayerOrgID, hold); err != nil {
			return err
		}
		out, err = testAccount(ctx, tx, a.SessionID)
		return err
	})
	return out, realtimeError(err)
}

// Start implements realtime.SessionBilling on the fake ledger.
func (b TestModeBilling) Start(ctx context.Context, sessionID string, billableFrom time.Time) error {
	if sessionID == "" || billableFrom.IsZero() {
		return ErrCreditInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	tag, err := b.store.pool.Exec(ctx, `
UPDATE app_test_ledger_sessions t SET billable_from=$2,
  offset_at_start_ms=(SELECT clock_offset_ms FROM app_test_ledger_accounts a WHERE a.org_id=t.org_id)
WHERE session_id=$1 AND billable_from IS NULL`, sessionID, billableFrom)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		var exists bool
		if err := b.store.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_test_ledger_sessions WHERE session_id=$1)`, sessionID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrNotFound
		}
	}
	return nil
}

// Accrue implements realtime.SessionBilling on the fake ledger: the gateway's clock reading plus
// however far the test clock was advanced since the session started.
func (b TestModeBilling) Accrue(ctx context.Context, sessionID string, cumSeconds int64) (realtime.Account, error) {
	if sessionID == "" || cumSeconds < 0 || cumSeconds > maxSessionSeconds {
		return realtime.Account{}, ErrCreditInvalid
	}
	return b.charge(ctx, sessionID, func(ctx context.Context, tx pgx.Tx) (realtime.Account, error) {
		return testCharge(ctx, tx, sessionID, cumSeconds, false)
	})
}

// Settle implements realtime.SessionBilling on the fake ledger, from the session record.
func (b TestModeBilling) Settle(ctx context.Context, sessionID string) (realtime.Account, error) {
	ctx = context.WithoutCancel(ctx)
	return b.charge(ctx, sessionID, func(ctx context.Context, tx pgx.Tx) (realtime.Account, error) {
		var (
			state, reason string
			ended, from   *time.Time
		)
		if err := tx.QueryRow(ctx, `
SELECT s.state, COALESCE(s.end_reason,''), s.ended_at, t.billable_from
FROM app_sessions s JOIN app_test_ledger_sessions t ON t.session_id=s.session_id WHERE s.session_id=$1`, sessionID).
			Scan(&state, &reason, &ended, &from); err != nil {
			return realtime.Account{}, err
		}
		if state != "ended" || ended == nil {
			return realtime.Account{}, ErrSessionNotReleased
		}
		var seconds int64
		if from != nil && reason != "unjoined" && ended.After(*from) {
			seconds = min(int64(ended.Sub(*from)/time.Second), maxSessionSeconds)
		}
		return testCharge(ctx, tx, sessionID, seconds, true)
	})
}

func (b TestModeBilling) charge(ctx context.Context, sessionID string, fn func(context.Context, pgx.Tx) (realtime.Account, error)) (realtime.Account, error) {
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	var org string
	if err := b.store.pool.QueryRow(ctx, `SELECT org_id FROM app_test_ledger_sessions WHERE session_id=$1`, sessionID).Scan(&org); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return realtime.Account{}, ErrNotFound
		}
		return realtime.Account{}, err
	}
	var out realtime.Account
	err := b.store.testTx(ctx, org, func(tx pgx.Tx) error {
		var err error
		out, err = fn(ctx, tx)
		return err
	})
	return out, err
}

// testCharge charges a test session up to cum seconds of its gateway clock (plus the fake clock
// advanced since its start), with the real ledger's caps; settle releases its hold.
func testCharge(ctx context.Context, tx pgx.Tx, sessionID string, cum int64, settle bool) (realtime.Account, error) {
	var (
		regime                                   string
		price, maxSpend, hold, charged, chargedS int64
		advancedMS                               int64
		settled                                  *time.Time
	)
	if err := tx.QueryRow(ctx, `
SELECT a.regime, t.price_micros_per_minute, t.max_spend_micros, t.hold_micros, t.charged_micros, t.charged_seconds,
       CASE WHEN t.billable_from IS NULL THEN 0 ELSE a.clock_offset_ms - t.offset_at_start_ms END, t.settled_at
FROM app_test_ledger_sessions t JOIN app_test_ledger_accounts a ON a.org_id=t.org_id
WHERE t.session_id=$1 FOR UPDATE OF t`, sessionID).
		Scan(&regime, &price, &maxSpend, &hold, &charged, &chargedS, &advancedMS, &settled); err != nil {
		return realtime.Account{}, err
	}
	if settled == nil {
		cum = min(cum+advancedMS/1000, maxSessionSeconds)
		due := SessionChargeMicros(cum, price) - charged
		if maxSpend > 0 {
			due = min(due, maxSpend-charged)
		}
		if regime == RegimeStrict {
			due = min(due, hold)
		}
		due = max(due, 0)
		fromHold := min(due, hold)
		release := fromHold
		if settle {
			release = hold
		}
		if _, err := tx.Exec(ctx, `
UPDATE app_test_ledger_sessions SET charged_micros=charged_micros+$2, hold_micros=$3, charged_seconds=GREATEST(charged_seconds,$4),
  settled_at=CASE WHEN $5 THEN clock_timestamp() END WHERE session_id=$1`,
			sessionID, due, hold-release, cum, settle); err != nil {
			return realtime.Account{}, err
		}
		if _, err := tx.Exec(ctx, `
UPDATE app_test_ledger_accounts a SET balance_micros=balance_micros-$2, held_micros=held_micros-$3, updated_at=clock_timestamp()
FROM app_test_ledger_sessions t WHERE t.session_id=$1 AND a.org_id=t.org_id`, sessionID, due, release); err != nil {
			return realtime.Account{}, err
		}
	}
	return testAccount(ctx, tx, sessionID)
}

func testAccount(ctx context.Context, tx pgx.Tx, sessionID string) (realtime.Account, error) {
	var out realtime.Account
	var regime string
	err := tx.QueryRow(ctx, `
SELECT a.regime, a.balance_micros, t.hold_micros, t.charged_micros,
  (SELECT COALESCE(sum(l.price_micros_per_minute),0)::bigint FROM app_test_ledger_sessions l JOIN app_sessions s ON s.session_id=l.session_id
   WHERE l.org_id=a.org_id AND l.settled_at IS NULL AND s.state<>'ended')
FROM app_test_ledger_sessions t JOIN app_test_ledger_accounts a ON a.org_id=t.org_id WHERE t.session_id=$1`, sessionID).
		Scan(&regime, &out.BalanceMicros, &out.HoldRemainingMicros, &out.ChargedMicros, &out.BurnMicrosPerMinute)
	out.Regime = realtime.Regime(regime)
	out.FloorMicros = CreditFloor(regime, out.BurnMicrosPerMinute, 0)
	return out, err
}

// testTx runs fn holding the test organization's fake account row lock, creating the account
// (strict, $5, the signup grant) the first time.
func (s *Store) testTx(ctx context.Context, org string, fn func(pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO app_test_ledger_accounts (org_id) VALUES ($1) ON CONFLICT (org_id) DO NOTHING`, org); err != nil {
		if isForeignKeyViolation(err) {
			return ErrNotFound
		}
		return err
	}
	var locked string
	if err := tx.QueryRow(ctx, `SELECT org_id FROM app_test_ledger_accounts WHERE org_id=$1 FOR UPDATE`, org).Scan(&locked); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// isForeignKeyViolation reports a reference to a missing row (SQLSTATE 23503).
func isForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}
