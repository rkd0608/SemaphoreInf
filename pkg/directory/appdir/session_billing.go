package appdir

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Realtime session billing (Plan 39 R4, ADR-151 §11, migration 0113): a metered (catalog)
// session is charged per connected second to its payer, from the same ledger and under the
// same account row lock as GPU compute (B8) and Model API holds.
//
// The gateway's clock is the bill. Every 60 s the gateway accrues the cumulative difference
// (ref session:<id>:<cum_seconds>); at the end, the settlement charges what is left from the
// session record (ref session:<id>:end), whether the gateway or the directory runs it.

const (
	// SessionConcurrencyDefault is the live metered sessions a payer may hold (ADR-151 §11.5).
	SessionConcurrencyDefault = 20
	// PlaygroundConcurrency is the live sessions one playground user may hold.
	PlaygroundConcurrency = 1
	// SignupCreditMicros is the free credit a verified user brings, once (ADR-151 §11.8).
	SignupCreditMicros = int64(5_000_000)
	signupRefPrefix    = "promo:signup:"
	// maxSessionSeconds bounds a cumulative clock reading: 31 days.
	maxSessionSeconds = int64(31 * 24 * 3600)
	// sessionSettleBatch bounds one directory settlement pass.
	sessionSettleBatch = 500

	// RegimePaying and RegimeStrict are the two credit regimes (ADR-151 §11.2).
	RegimePaying = "paying"
	RegimeStrict = "strict"
	// PurposePlayground marks a console playground session.
	PurposePlayground = "playground"
)

var (
	// ErrConcurrencyLimit refuses a session past the payer's (or playground user's) live cap.
	ErrConcurrencyLimit = errors.New("appdir: the payer is at its live realtime session limit")
	// ErrSessionNotReleased is a settlement asked for before the session's release is recorded.
	ErrSessionNotReleased = errors.New("appdir: the session has not been released")
)

// SessionAdmission is one metered session to admit for billing.
type SessionAdmission struct {
	SessionID            string
	PayerOrgID           string
	OwnerOrgID, App      string
	ModelRef             string
	Revision             string
	PriceMicrosPerMinute int64
	MaxSessionSeconds    int64
	MaxSpendMicros       int64
	Purpose              string
	PlaygroundUserID     string
	EndUserID            string
	// ConcurrencyLimit overrides SessionConcurrencyDefault when positive.
	ConcurrencyLimit int
}

// SessionAccount is the payer's view after an admission, accrual or settlement: enough for the
// gateway to decide warnings and cut-off with no further read (ADR-151 §11.4).
type SessionAccount struct {
	Regime              string
	BalanceMicros       int64
	FloorMicros         int64
	BurnMicrosPerMinute int64
	HoldRemainingMicros int64
	ChargedMicros       int64
}

// SessionChargeMicros is floor(seconds × price per minute / 60). Both inputs are bounded by
// validation (31 days, $1,000 a minute), so the product stays far from int64 overflow.
func SessionChargeMicros(seconds, microsPerMinute int64) int64 {
	if seconds <= 0 || microsPerMinute <= 0 {
		return 0
	}
	return seconds * microsPerMinute / 60
}

// CreditFloor is the lowest balance an organization may reach: zero (less any approved credit
// limit) for strict organizations, −max($25, 15 minutes of total burn) for paying ones.
func CreditFloor(regime string, burnPerMinute, creditLimit int64) int64 {
	if regime != RegimePaying {
		return -creditLimit
	}
	return -max(floorMinimumMicros, floorBurnMinutes*burnPerMinute) - creditLimit
}

// AdmitSession checks the payer before the replica is dialed and records the session's billing
// state (ADR-151 §11.3). Retrying an admitted session returns its current account.
func (s *Store) AdmitSession(ctx context.Context, a SessionAdmission) (SessionAccount, error) {
	if err := validSessionAdmission(a); err != nil {
		return SessionAccount{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	var out SessionAccount
	err := s.creditTx(ctx, a.PayerOrgID, func(tx pgx.Tx) error {
		var payer string
		err := tx.QueryRow(ctx, `SELECT payer_org_id FROM app_session_billing WHERE session_id=$1`, a.SessionID).Scan(&payer)
		switch {
		case err == nil && payer != a.PayerOrgID:
			return ErrCreditInvalid // the session is already admitted for another payer
		case err == nil:
			out, err = sessionAccount(ctx, tx, a.SessionID)
			return err
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		p, err := readCreditPolicy(ctx, tx, a.PayerOrgID)
		if err != nil {
			return err
		}
		available := p.balance - p.held + p.creditLimit
		if available < a.PriceMicrosPerMinute {
			return ErrInsufficientCredit
		}
		limitRoom := int64(MaxCreditMicros)
		if p.monthlyLimit != nil {
			limitRoom = *p.monthlyLimit - p.monthSpent - p.held
			if limitRoom <= 0 {
				return ErrSpendLimitReached
			}
		}
		if err := checkSessionCaps(ctx, tx, a); err != nil {
			return err
		}
		var hold int64
		if p.regime == RegimeStrict {
			hold = min(available, limitRoom)
			if a.MaxSessionSeconds > 0 {
				hold = min(hold, SessionChargeMicros(a.MaxSessionSeconds, a.PriceMicrosPerMinute))
			}
			if a.MaxSpendMicros > 0 {
				hold = min(hold, a.MaxSpendMicros)
			}
			if a.Purpose == PurposePlayground {
				left, err := strictPlaygroundLimits(ctx, tx, a.PlaygroundUserID)
				if err != nil {
					return err
				}
				// The hold ends the session at today's limit: the gateway cuts at hold exhaustion.
				hold = min(hold, SessionChargeMicros(left, a.PriceMicrosPerMinute))
			}
		}
		model, _, _ := strings.Cut(a.ModelRef, "@")
		if _, err := tx.Exec(ctx, `
INSERT INTO app_session_billing (session_id, payer_org_id, owner_org_id, app, model, revision, purpose,
  playground_user_id, end_user_id, regime, price_micros_per_minute, max_spend_micros, hold_micros)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
			a.SessionID, a.PayerOrgID, a.OwnerOrgID, a.App, model, a.Revision, a.Purpose,
			a.PlaygroundUserID, a.EndUserID, p.regime, a.PriceMicrosPerMinute, a.MaxSpendMicros, hold); err != nil {
			var pgErr *pgconn.PgError
			switch {
			case errors.As(err, &pgErr) && pgErr.ConstraintName == "app_session_billing_session_id_fkey":
				return ErrNotFound
			case errors.As(err, &pgErr) && pgErr.ConstraintName == "app_session_billing_pkey":
				return ErrCreditInvalid // admitted at the same moment for another payer
			}
			return err
		}
		if hold > 0 {
			if _, err := tx.Exec(ctx, `UPDATE app_org_credit_accounts SET held_micros=held_micros+$2, updated_at=clock_timestamp() WHERE org_id=$1`, a.PayerOrgID, hold); err != nil {
				return err
			}
		}
		out, err = sessionAccount(ctx, tx, a.SessionID)
		return err
	})
	return out, err
}

// strictPlaygroundLimits applies a strict user's free playground limits (Plan 39 §9a): refused
// once the free playground is closed for the day or the user's daily minutes are used; otherwise
// the seconds left today.
func strictPlaygroundLimits(ctx context.Context, tx pgx.Tx, userID string) (int64, error) {
	if err := freePlaygroundOpen(ctx, tx); err != nil {
		return 0, err
	}
	left, err := playgroundSecondsLeft(ctx, tx, userID)
	if err != nil {
		return 0, err
	}
	if left <= 0 {
		refusal := *ErrPlaygroundDailyLimit
		refusal.RetryAfter = untilNextUTCDay(time.Now())
		return 0, &refusal
	}
	return left, nil
}

func validSessionAdmission(a SessionAdmission) error {
	switch {
	case !validSessionID(a.SessionID) || a.PayerOrgID == "":
		return ErrCreditInvalid
	case a.PriceMicrosPerMinute <= 0 || a.PriceMicrosPerMinute > 1_000_000_000:
		return ErrCreditInvalid
	case a.MaxSessionSeconds < 0 || a.MaxSessionSeconds > maxSessionSeconds:
		return ErrCreditInvalid
	case a.MaxSpendMicros < 0 || a.MaxSpendMicros > MaxCreditMicros:
		return ErrCreditInvalid
	case a.Purpose == PurposePlayground && a.PlaygroundUserID == "":
		return ErrCreditInvalid
	}
	return nil
}

// validSessionID keeps ledger refs unambiguous: session:<id>:<n> must not admit a ':' in <id>.
func validSessionID(id string) bool {
	if id == "" || len(id) > 200 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.') {
			return false
		}
	}
	return true
}

// checkSessionCaps counts the payer's live metered sessions across all owners, and a playground
// user's own. A session whose release is recorded no longer counts, settled or not.
func checkSessionCaps(ctx context.Context, tx pgx.Tx, a SessionAdmission) error {
	limit := a.ConcurrencyLimit
	if limit <= 0 {
		limit = SessionConcurrencyDefault
	}
	var payerLive int
	if err := tx.QueryRow(ctx, `
SELECT count(*) FROM app_session_billing b JOIN app_sessions s ON s.session_id=b.session_id
WHERE b.payer_org_id=$1 AND b.settled_at IS NULL AND s.state<>'ended'`, a.PayerOrgID).Scan(&payerLive); err != nil {
		return err
	}
	if payerLive >= limit {
		return ErrConcurrencyLimit
	}
	if a.PlaygroundUserID == "" {
		return nil
	}
	// A playground user may be a member of several payers, whose account locks do not exclude
	// each other: the user's own transaction lock serializes their admissions.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('playground:' || $1, 0))`, a.PlaygroundUserID); err != nil {
		return err
	}
	var userLive int
	if err := tx.QueryRow(ctx, `
SELECT count(*) FROM app_session_billing b JOIN app_sessions s ON s.session_id=b.session_id
WHERE b.playground_user_id=$1 AND b.settled_at IS NULL AND s.state<>'ended'`, a.PlaygroundUserID).Scan(&userLive); err != nil {
		return err
	}
	if userLive >= PlaygroundConcurrency {
		return ErrConcurrencyLimit
	}
	return nil
}

// StartSession records billable_from: the first upstream frame relayed. The first value stays.
func (s *Store) StartSession(ctx context.Context, sessionID string, billableFrom time.Time) error {
	if sessionID == "" || billableFrom.IsZero() {
		return ErrCreditInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	tag, err := s.pool.Exec(ctx, `
UPDATE app_session_billing SET billable_from=COALESCE(billable_from, $2) WHERE session_id=$1`, sessionID, billableFrom)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	return nil
}

// AccrueSession charges the session up to cumSeconds of connected time on the gateway's clock:
// due = floor(cum × price / 60) − charged, capped by the session's spend cap and, for a strict
// payer, by what is left of its hold. A retried or stale accrual charges nothing.
func (s *Store) AccrueSession(ctx context.Context, sessionID string, cumSeconds int64) (SessionAccount, error) {
	if sessionID == "" || cumSeconds < 0 || cumSeconds > maxSessionSeconds {
		return SessionAccount{}, ErrCreditInvalid
	}
	return s.chargeSession(ctx, sessionID, func(ctx context.Context, tx pgx.Tx, b *sessionBilling) (int64, string, error) {
		if b.settled {
			return 0, "", nil
		}
		if b.billableFrom == nil {
			// Accrued without a recorded start: the start is implied by the clock reading.
			if _, err := tx.Exec(ctx, `
UPDATE app_session_billing SET billable_from=clock_timestamp()-make_interval(secs=>$2) WHERE session_id=$1`, b.id, cumSeconds); err != nil {
				return 0, "", err
			}
		}
		return cumSeconds, fmt.Sprintf("session:%s:%d", b.id, cumSeconds), nil
	})
}

// SettleSession makes the final charge from the session record alone (ADR-151 §11.5):
// seconds = floor((ended_at − billable_from) / 1 s), ref session:<id>:end, then releases what
// is left of a strict hold. The gateway runs it after its release; the directory runs it for a
// session whose gateway was lost. Either way the charge is the same, and made once.
func (s *Store) SettleSession(ctx context.Context, sessionID string) (SessionAccount, error) {
	if sessionID == "" {
		return SessionAccount{}, ErrCreditInvalid
	}
	// Settlement must outlive a gateway request whose client has gone away.
	ctx = context.WithoutCancel(ctx)
	return s.chargeSession(ctx, sessionID, func(ctx context.Context, tx pgx.Tx, b *sessionBilling) (int64, string, error) {
		if b.settled {
			return 0, "", nil
		}
		var (
			state, reason string
			ended         *time.Time
		)
		if err := tx.QueryRow(ctx, `SELECT state, COALESCE(end_reason,''), ended_at FROM app_sessions WHERE session_id=$1`, b.id).
			Scan(&state, &reason, &ended); err != nil {
			return 0, "", err
		}
		if state != "ended" || ended == nil {
			return 0, "", ErrSessionNotReleased
		}
		var seconds int64
		if b.billableFrom != nil && reason != "unjoined" && ended.After(*b.billableFrom) {
			seconds = min(int64(ended.Sub(*b.billableFrom)/time.Second), maxSessionSeconds)
		}
		b.settle, b.connected = true, seconds
		return seconds, fmt.Sprintf("session:%s:end", b.id), nil
	})
}

// SettleEndedSessions is the directory's settlement: every metered session whose release is
// recorded but which no gateway settled (a lost gateway) is settled from its record.
func (s *Store) SettleEndedSessions(ctx context.Context) (int, error) {
	list, cancel := context.WithTimeout(ctx, computeMeterTimeout)
	defer cancel()
	rows, err := s.pool.Query(list, `
SELECT b.session_id FROM app_session_billing b JOIN app_sessions s ON s.session_id=b.session_id
WHERE b.settled_at IS NULL AND s.state='ended' AND s.ended_at IS NOT NULL
ORDER BY s.ended_at, b.session_id LIMIT $1`, sessionSettleBatch)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	var failed []error
	settled := 0
	for _, id := range ids {
		if _, err := s.SettleSession(ctx, id); err != nil {
			failed = append(failed, fmt.Errorf("settle session %s: %w", id, err))
			continue
		}
		settled++
	}
	return settled, errors.Join(failed...)
}

type sessionBilling struct {
	id, payer, regime, model, revision string
	price, maxSpend, hold, charged     int64
	chargedSeconds                     int64
	billableFrom                       *time.Time
	settled                            bool
	// settle marks the final settlement: the hold is released and the row closed with the
	// session's connected seconds from its record.
	settle    bool
	connected int64
}

// chargeSession runs one accrual or settlement under the payer's account row lock. pick reads
// the cumulative seconds to charge up to and the ledger ref.
func (s *Store) chargeSession(ctx context.Context, sessionID string,
	pick func(context.Context, pgx.Tx, *sessionBilling) (int64, string, error)) (SessionAccount, error) {
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	var payer string
	if err := s.pool.QueryRow(ctx, `SELECT payer_org_id FROM app_session_billing WHERE session_id=$1`, sessionID).Scan(&payer); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SessionAccount{}, ErrNotFound
		}
		return SessionAccount{}, err
	}
	var out SessionAccount
	err := s.creditTx(ctx, payer, func(tx pgx.Tx) error {
		b, err := lockSessionBilling(ctx, tx, sessionID)
		if err != nil {
			return err
		}
		// The payer's regime now, not at admission: a first paid top-up moves sessions already
		// running to the paying regime (ADR-151 §11.2).
		p, err := readCreditPolicy(ctx, tx, b.payer)
		if err != nil {
			return err
		}
		b.regime = p.regime
		cum, ref, err := pick(ctx, tx, &b)
		if err != nil {
			return err
		}
		if ref != "" {
			if err := chargeSessionTo(ctx, tx, &b, cum, ref); err != nil {
				return err
			}
		}
		if b.settle {
			if _, err := tx.Exec(ctx, `
UPDATE app_org_credit_accounts SET held_micros=held_micros-$2, updated_at=clock_timestamp() WHERE org_id=$1`, b.payer, b.hold); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
UPDATE app_session_billing SET hold_micros=0, connected_seconds=$2, settled_at=clock_timestamp() WHERE session_id=$1`, b.id, b.connected); err != nil {
				return err
			}
			b.hold = 0
		}
		p, burn, err := applyCreditPolicy(ctx, tx, b.payer, nil)
		if err != nil {
			return err
		}
		out = accountView(p, burn, b.hold, b.charged)
		return nil
	})
	return out, err
}

func lockSessionBilling(ctx context.Context, tx pgx.Tx, sessionID string) (sessionBilling, error) {
	b := sessionBilling{id: sessionID}
	var settledAt *time.Time
	err := tx.QueryRow(ctx, `
SELECT payer_org_id, regime, model, revision, price_micros_per_minute, max_spend_micros, hold_micros,
       charged_micros, charged_seconds, billable_from, settled_at
FROM app_session_billing WHERE session_id=$1 FOR UPDATE`, sessionID).
		Scan(&b.payer, &b.regime, &b.model, &b.revision, &b.price, &b.maxSpend, &b.hold,
			&b.charged, &b.chargedSeconds, &b.billableFrom, &settledAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrNotFound
	}
	b.settled = settledAt != nil
	return b, err
}

// chargeSessionTo charges the cumulative difference up to cum seconds with one ledger entry.
func chargeSessionTo(ctx context.Context, tx pgx.Tx, b *sessionBilling, cum int64, ref string) error {
	due := SessionChargeMicros(cum, b.price) - b.charged
	if b.maxSpend > 0 {
		due = min(due, b.maxSpend-b.charged)
	}
	if b.regime == RegimeStrict {
		// A strict payer never goes below zero: the gateway closes the session as its hold
		// runs out, so seconds past it are not charged.
		due = min(due, b.hold)
	}
	// A hold placed while strict is spent first, also after the payer became paying.
	fromHold := min(due, b.hold)
	if due <= 0 {
		return nil
	}
	tag, err := tx.Exec(ctx, `
INSERT INTO app_org_credit_entries (org_id, kind, status, ref, model, revision, session_id, seconds, amount_micros)
VALUES ($1,'session','charged',$2,$3,$4,$5,$6,$7) ON CONFLICT (org_id, ref) WHERE ref <> '' DO NOTHING`,
		b.payer, ref, b.model, b.revision, b.id, max(cum-b.chargedSeconds, 0), due)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	held := max(fromHold, 0)
	if err := debitCredit(ctx, tx, b.payer, due, held); err != nil {
		return err
	}
	b.charged += due
	b.hold -= held
	b.chargedSeconds = max(cum, b.chargedSeconds)
	_, err = tx.Exec(ctx, `
UPDATE app_session_billing SET charged_micros=$2, hold_micros=$3, charged_seconds=$4 WHERE session_id=$1`,
		b.id, b.charged, b.hold, b.chargedSeconds)
	return err
}

// sessionAccount reads the payer's view for one session, inside the payer's locked transaction.
func sessionAccount(ctx context.Context, tx pgx.Tx, sessionID string) (SessionAccount, error) {
	var payer string
	var out SessionAccount
	if err := tx.QueryRow(ctx, `
SELECT payer_org_id, hold_micros, charged_micros FROM app_session_billing WHERE session_id=$1`, sessionID).
		Scan(&payer, &out.HoldRemainingMicros, &out.ChargedMicros); err != nil {
		return out, err
	}
	p, err := readCreditPolicy(ctx, tx, payer)
	if err != nil {
		return out, err
	}
	burn, err := readOrgBurn(ctx, tx, payer)
	if err != nil {
		return out, err
	}
	return accountView(p, burn, out.HoldRemainingMicros, out.ChargedMicros), nil
}

// accountView is the gateway's view: the floor includes the monthly limit, and the burn is the
// organization's total, sessions and GPU compute, since both run it toward that floor.
func accountView(p creditPolicy, burn orgBurn, hold, charged int64) SessionAccount {
	return SessionAccount{Regime: p.regime, BalanceMicros: p.balance, FloorMicros: effectiveFloor(p, burn.total()),
		BurnMicrosPerMinute: burn.total(), HoldRemainingMicros: hold, ChargedMicros: charged}
}

// creditTx runs fn in one transaction holding the organization's credit account row lock.
func (s *Store) creditTx(ctx context.Context, org string, fn func(pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockCreditAccount(ctx, tx, org); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// GrantSignupCredit adds the $5 free credit of a verified user to an organization the user is a
// member of, at most once per user across every organization (ADR-151 §11.8). The caller has
// verified the user. It reports whether this call added the credit.
func (s *Store) GrantSignupCredit(ctx context.Context, org, userID string) (bool, error) {
	if org == "" || userID == "" || len(userID) > 180 {
		return false, ErrCreditInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	added := false
	err := s.creditTx(ctx, org, func(tx pgx.Tx) error {
		var member bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_org_members WHERE org_id=$1 AND subject=$2)`, org, userID).Scan(&member); err != nil {
			return err
		}
		if !member {
			return ErrNotFound
		}
		ref := signupRefPrefix + userID
		// Once per user, across organizations and surviving their deletion.
		tag, err := tx.Exec(ctx, `INSERT INTO app_signup_credits (user_id, org_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, userID, org)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO app_org_credit_entries (org_id, kind, status, ref, amount_micros) VALUES ($1,'credit','credit_added',$2,$3)`,
			org, ref, SignupCreditMicros); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
UPDATE app_org_credit_accounts SET balance_micros=balance_micros+$2, credit_low_warned_at=NULL, updated_at=clock_timestamp() WHERE org_id=$1`, org, SignupCreditMicros); err != nil {
			return err
		}
		added = true
		return auditOrg(ctx, tx, org, orgActor{kind: "system", id: "billing"}, "billing.credit.added", fmt.Sprintf("%d micro-USD (%s)", SignupCreditMicros, ref))
	})
	return added, err
}

// SessionRevenueMicros is what payers were charged for realtime sessions of one catalog model
// revision since a time: the revenue side of the catalog loss cap (ADR-152 §6.4).
func (s *Store) SessionRevenueMicros(ctx context.Context, model, revision string, since time.Time) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	var total int64
	err := s.pool.QueryRow(ctx, `
SELECT COALESCE(sum(amount_micros),0)::bigint FROM app_org_credit_entries
WHERE kind='session' AND model=$1 AND revision=$2 AND created_at>=$3`, model, revision, since).Scan(&total)
	return total, err
}
