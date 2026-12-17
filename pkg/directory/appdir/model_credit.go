package appdir

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Model APIs credit (migration 0096): prepaid micro-USD per organization, spent by holds that
// become charges only when a response is fully delivered.

const (
	// OrgInvokeModels lets a key call Model APIs, charged to the organization's credit.
	OrgInvokeModels = "models:invoke"

	creditTimeout     = 5 * time.Second
	creditHoldLife    = 15 * time.Minute
	creditEntriesPage = 50
	// MaxCreditMicros bounds one grant or limit so sums stay far from int64 overflow.
	MaxCreditMicros = int64(1_000_000) * 1_000_000
)

var (
	// ErrInsufficientCredit refuses a request the balance cannot cover.
	ErrInsufficientCredit = errors.New("appdir: credit does not cover this request")
	// ErrSpendLimitReached refuses a request that would pass the monthly limit.
	ErrSpendLimitReached = errors.New("appdir: request would pass the monthly spending limit")
	// ErrCreditInvalid is a malformed amount or hold.
	ErrCreditInvalid = errors.New("appdir: invalid credit amount")
)

// CreditAccount is an organization's credit and this month's spend.
type CreditAccount struct {
	BalanceMicros      int64  `json:"balance_micros"`
	HeldMicros         int64  `json:"held_micros"`
	MonthSpentMicros   int64  `json:"month_spent_micros"`
	MonthRequests      int64  `json:"month_requests"`
	MonthCharacters    int64  `json:"month_characters"`
	MonthlyLimitMicros *int64 `json:"monthly_limit_micros"`
	// OwedMicros is what a paying organization spent below zero (ADR-151 §11.2); the next
	// top-up pays it first.
	OwedMicros int64 `json:"owed_micros,omitempty"`
	// Regime is paying (at least one paid top-up) or strict (free credit only).
	Regime string `json:"regime"`
	// FloorMicros is the lowest balance the organization may reach: 0 for strict
	// organizations, −max($25, 15 minutes of total burn) for paying ones.
	FloorMicros int64 `json:"floor_micros"`
}

// CreditEntry is one row of the charges table.
type CreditEntry struct {
	ID           string    `json:"id"`
	At           time.Time `json:"at"`
	Kind         string    `json:"kind"`
	Model        string    `json:"model,omitempty"`
	KeyName      string    `json:"key_name,omitempty"`
	Characters   *int64    `json:"characters,omitempty"`
	AudioSeconds *float64  `json:"audio_seconds,omitempty"`
	AmountMicros int64     `json:"amount_micros"`
	Status       string    `json:"status"`
	// Compute entries (Plan 39 B8): GPU time of one allocation of an app.
	App          string   `json:"app,omitempty"`
	AllocationID string   `json:"allocation_id,omitempty"`
	GPUSeconds   *float64 `json:"gpu_seconds,omitempty"`
	// Session entries (ADR-151 §11): connected seconds of one realtime session.
	SessionID string `json:"session_id,omitempty"`
	Seconds   *int64 `json:"seconds,omitempty"`
}

// CreditHold reserves the cost of one request. Settle it with CommitCreditHold or
// ReleaseCreditHold; an unsettled hold expires and is released.
type CreditHold struct {
	ExpiresAt    time.Time `json:"expires_at"`
	ID           string    `json:"id"`
	Org          string    `json:"org"`
	AmountMicros int64     `json:"amount_micros"`
	ActorLabel   string    `json:"actor_label"`
}

// CreditRequest describes a request about to run.
type CreditRequest struct {
	Model        string
	Characters   int
	AmountMicros int64
}

// CreditAccount returns the organization's balance and this month's spend.
func (s *Store) CreditAccount(ctx context.Context, token, org string) (CreditAccount, error) {
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	var out CreditAccount
	err := s.orgTx(ctx, token, org, OrgReadUsage, false, func(tx pgx.Tx, _ orgActor) error {
		var err error
		out, err = readCreditAccount(ctx, tx, org)
		return err
	})
	return out, err
}

// CreditEntries is the legacy array contract; incomplete histories require paging.
func (s *Store) CreditEntries(ctx context.Context, token, org string) ([]CreditEntry, error) {
	p, err := s.CreditEntriesPage(ctx, token, org, "")
	if err == nil && p.NextCursor != "" {
		err = ErrListRequiresPaging
	}
	return p.Charges, err
}

// CreditEntriesPage reauthorizes each page and orders ties by immutable entry ID.
func (s *Store) CreditEntriesPage(ctx context.Context, token, org, cursor string) (CreditEntriesPage, error) {
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	out := CreditEntriesPage{Charges: []CreditEntry{}}
	err := s.orgTx(ctx, token, org, OrgReadUsage, false, func(tx pgx.Tx, _ orgActor) error {
		c, err := decodeListCursor(cursor, "charges", org)
		if err != nil {
			return err
		}
		var afterID int64
		if c.After != "" {
			if _, err := fmt.Sscanf(c.After, "cre_%d", &afterID); err != nil || afterID <= 0 || fmt.Sprintf("cre_%d", afterID) != c.After || c.At.IsZero() {
				return ErrInvalid
			}
		}
		rows, err := tx.Query(ctx, `
SELECT entry_id, created_at, kind, status, model, actor_label, characters, audio_ms, amount_micros,
       e.app, e.allocation_id, e.gpu_ms, e.session_id, e.seconds
FROM app_org_credit_entries e WHERE org_id=$1 AND ($2::bigint=0 OR (created_at,entry_id)<($3,$2)) ORDER BY created_at DESC, entry_id DESC LIMIT $4`, org, afterID, c.At, creditEntriesPage+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				e          CreditEntry
				id         int64
				characters int64
				audioMS    int64
				gpuMS      int64
				seconds    int64
			)
			if err := rows.Scan(&id, &e.At, &e.Kind, &e.Status, &e.Model, &e.KeyName, &characters, &audioMS, &e.AmountMicros,
				&e.App, &e.AllocationID, &gpuMS, &e.SessionID, &seconds); err != nil {
				return err
			}
			e.ID = fmt.Sprintf("cre_%d", id)
			if e.Kind == "charge" {
				seconds := float64(audioMS) / 1000
				e.Characters, e.AudioSeconds = &characters, &seconds
			}
			if e.Kind == "compute" {
				gpuSeconds := float64(gpuMS) / 1000
				e.GPUSeconds = &gpuSeconds
			}
			if e.Kind == "session" {
				e.Seconds = &seconds
			}
			out.Charges = append(out.Charges, e)
		}
		if len(out.Charges) > creditEntriesPage {
			out.Charges = out.Charges[:creditEntriesPage]
			last := out.Charges[creditEntriesPage-1]
			c.After = last.ID
			c.At = last.At
			out.NextCursor = encodeListCursor(c)
		}
		return rows.Err()
	})
	return out, err
}

// SetCreditLimit sets the monthly spending limit, or removes it with nil. Owners and admins only.
func (s *Store) SetCreditLimit(ctx context.Context, token, org string, limit *int64) (CreditAccount, error) {
	if limit != nil && (*limit < 0 || *limit > MaxCreditMicros) {
		return CreditAccount{}, ErrCreditInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	var out CreditAccount
	err := s.orgTx(ctx, token, org, orgManage, true, func(tx pgx.Tx, actor orgActor) error {
		if _, err := tx.Exec(ctx, `
INSERT INTO app_org_credit_accounts (org_id, monthly_limit_micros) VALUES ($1,$2)
ON CONFLICT (org_id) DO UPDATE SET monthly_limit_micros=EXCLUDED.monthly_limit_micros, updated_at=clock_timestamp()`, org, limit); err != nil {
			return err
		}
		target := "none"
		if limit != nil {
			target = fmt.Sprintf("%d micro-USD", *limit)
		}
		if err := auditOrg(ctx, tx, org, actor, "billing.limit.set", target); err != nil {
			return err
		}
		var err error
		out, err = readCreditAccount(ctx, tx, org)
		return err
	})
	return out, err
}

// AuthorizeCreditPurchase checks that the caller may add credit, before a payment page is made.
func (s *Store) AuthorizeCreditPurchase(ctx context.Context, token, org string, amount int64) error {
	if amount <= 0 || amount > MaxCreditMicros {
		return ErrCreditInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	return s.orgTx(ctx, token, org, orgManage, true, func(tx pgx.Tx, actor orgActor) error {
		return auditOrg(ctx, tx, org, actor, "billing.checkout.started", fmt.Sprintf("%d micro-USD", amount))
	})
}

// GrantCredit adds paid credit once per ref (for example stripe:<checkout session id>). It is
// called by the payment webhook, not by a member, and reports whether this call added it. The
// first stripe: credit makes the organization paying (ADR-151 §11.2), in this transaction, so
// sessions already running move to the paying regime with it. Signup credit has its own path.
func (s *Store) GrantCredit(ctx context.Context, org string, amount int64, ref string) (bool, error) {
	if amount <= 0 || amount > MaxCreditMicros || ref == "" || len(ref) > 200 || strings.HasPrefix(ref, signupRefPrefix) {
		return false, ErrCreditInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockCreditAccount(ctx, tx, org); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `
INSERT INTO app_org_credit_entries (org_id, kind, status, ref, amount_micros)
VALUES ($1,'credit','credit_added',$2,$3) ON CONFLICT (org_id, ref) WHERE ref <> '' DO NOTHING`, org, ref, amount)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		return false, tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, `
UPDATE app_org_credit_accounts SET balance_micros=balance_micros+$2, credit_low_warned_at=NULL,
  first_paid_at=CASE WHEN $3 THEN COALESCE(first_paid_at, clock_timestamp()) ELSE first_paid_at END,
  updated_at=clock_timestamp() WHERE org_id=$1`, org, amount, strings.HasPrefix(ref, "stripe:")); err != nil {
		return false, err
	}
	payments := orgActor{kind: "system", id: "payments"}
	if err := auditOrg(ctx, tx, org, payments, "billing.credit.added", fmt.Sprintf("%d micro-USD (%s)", amount, ref)); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// ReserveCredit authorizes the caller to invoke a model for org and holds the request's cost.
// An empty org takes the organization of the calling key. Expired holds are released first.
func (s *Store) ReserveCredit(ctx context.Context, token, org string, req CreditRequest) (CreditHold, error) {
	if req.AmountMicros < 0 || req.AmountMicros > MaxCreditMicros || req.Characters < 0 || req.Model == "" {
		return CreditHold{}, ErrCreditInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, creditTimeout)
	defer cancel()
	if org == "" {
		actor, err := lookupOrgActor(ctx, s.pool, token)
		if err != nil {
			return CreditHold{}, err
		}
		if actor.kind != "service_key" {
			return CreditHold{}, ErrUnauthorized
		}
		org = actor.org
	}
	var hold CreditHold
	err := s.orgTx(ctx, token, org, OrgInvokeModels, true, func(tx pgx.Tx, actor orgActor) error {
		if err := lockCreditAccount(ctx, tx, org); err != nil {
			return err
		}
		if err := releaseExpiredHolds(ctx, tx, org); err != nil {
			return err
		}
		if err := checkReserveRoom(ctx, tx, org, req.AmountMicros); err != nil {
			return err
		}
		label, err := actorLabel(ctx, tx, actor)
		if err != nil {
			return err
		}
		hold = CreditHold{ID: newHoldID(), Org: org, AmountMicros: req.AmountMicros, ActorLabel: label}
		if err := tx.QueryRow(ctx, `
INSERT INTO app_org_credit_holds (hold_id, org_id, model, actor_kind, actor_id, actor_label, characters, amount_micros, expires_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,clock_timestamp()+$9::interval) RETURNING expires_at`,
			hold.ID, org, req.Model, actor.kind, actor.id, label, req.Characters, req.AmountMicros, pgInterval(creditHoldLife)).Scan(&hold.ExpiresAt); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE app_org_credit_accounts SET held_micros=held_micros+$2, updated_at=clock_timestamp() WHERE org_id=$1`, org, req.AmountMicros)
		return err
	})
	return hold, err
}

// CommitCreditHold turns a hold into a charge: the response was delivered in full.
func (s *Store) CommitCreditHold(ctx context.Context, hold CreditHold, audio time.Duration) error {
	return s.settleCreditHold(ctx, hold, audio, true)
}

// ReleaseCreditHold returns a hold's credit and records the request as not charged.
func (s *Store) ReleaseCreditHold(ctx context.Context, hold CreditHold, audio time.Duration) error {
	return s.settleCreditHold(ctx, hold, audio, false)
}

func (s *Store) settleCreditHold(ctx context.Context, hold CreditHold, audio time.Duration, charge bool) error {
	if !strings.HasPrefix(hold.ID, "hld_") || hold.Org == "" {
		return ErrCreditInvalid
	}
	// Settlement must outlive a request whose client has gone away.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), creditTimeout)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockCreditAccount(ctx, tx, hold.Org); err != nil {
		return err
	}
	if err := settleHold(ctx, tx, hold.Org, hold.ID, max(audio, 0).Milliseconds(), charge); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// settleHold removes one hold and writes its entry. A hold already settled or expired is a no-op.
func settleHold(ctx context.Context, tx pgx.Tx, org, id string, audioMS int64, charge bool) error {
	var (
		model, label string
		characters   int
		amount       int64
	)
	err := tx.QueryRow(ctx, `
DELETE FROM app_org_credit_holds WHERE hold_id=$1 AND org_id=$2
RETURNING model, actor_label, characters, amount_micros`, id, org).Scan(&model, &label, &characters, &amount)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	status, charged := "not_charged", int64(0)
	if charge {
		status, charged = "charged", amount
	}
	if _, err := tx.Exec(ctx, `
UPDATE app_org_credit_accounts
SET held_micros=held_micros-$2, balance_micros=balance_micros-$3, updated_at=clock_timestamp() WHERE org_id=$1`, org, amount, charged); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
INSERT INTO app_org_credit_entries (org_id, kind, status, model, actor_label, characters, audio_ms, amount_micros)
VALUES ($1,'charge',$2,$3,$4,$5,$6,$7)`, org, status, model, label, characters, audioMS, charged)
	return err
}

// checkReserveRoom refuses a Model API hold that would take the organization past its floor
// (ADR-151 §11.7): a strict organization needs the whole amount available; a paying one may
// spend into what it owes, down to −max($25, 15 minutes of total burn).
func checkReserveRoom(ctx context.Context, tx pgx.Tx, org string, amount int64) error {
	p, err := readCreditPolicy(ctx, tx, org)
	if err != nil {
		return err
	}
	after := p.balance - p.held - amount
	floor := CreditFloor(p.regime, 0, p.creditLimit)
	if after < floor && p.regime == RegimePaying {
		// Only a burn-widened floor can still admit it; read the burn only then.
		burn, err := readOrgBurn(ctx, tx, org)
		if err != nil {
			return err
		}
		floor = CreditFloor(p.regime, burn.total(), p.creditLimit)
	}
	if after < floor {
		return ErrInsufficientCredit
	}
	if p.monthlyLimit != nil && p.monthSpent+p.held+amount > *p.monthlyLimit {
		return ErrSpendLimitReached
	}
	return nil
}

func releaseExpiredHolds(ctx context.Context, tx pgx.Tx, org string) error {
	rows, err := tx.Query(ctx, `SELECT hold_id FROM app_org_credit_holds WHERE org_id=$1 AND expires_at<=clock_timestamp()`, org)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := settleHold(ctx, tx, org, id, 0, false); err != nil {
			return err
		}
	}
	return nil
}

// lockCreditAccount creates the account if needed and locks its row for this transaction.
func lockCreditAccount(ctx context.Context, tx pgx.Tx, org string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO app_org_credit_accounts (org_id) VALUES ($1) ON CONFLICT (org_id) DO NOTHING`, org); err != nil {
		if strings.Contains(err.Error(), "foreign key") {
			return ErrNotFound
		}
		return err
	}
	var locked string
	return tx.QueryRow(ctx, `SELECT org_id FROM app_org_credit_accounts WHERE org_id=$1 FOR UPDATE`, org).Scan(&locked)
}

func readCreditAccount(ctx context.Context, tx pgx.Tx, org string) (CreditAccount, error) {
	out := CreditAccount{Regime: RegimeStrict}
	var firstPaid *time.Time
	var creditLimit int64
	err := tx.QueryRow(ctx, `
SELECT balance_micros, held_micros, monthly_limit_micros, first_paid_at, credit_limit_micros
FROM app_org_credit_accounts WHERE org_id=$1`, org).
		Scan(&out.BalanceMicros, &out.HeldMicros, &out.MonthlyLimitMicros, &firstPaid, &creditLimit)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return CreditAccount{}, err
	}
	if firstPaid != nil {
		out.Regime = RegimePaying
	}
	if out.BalanceMicros < 0 {
		out.OwedMicros, out.BalanceMicros = -out.BalanceMicros, 0
	}
	burn, err := readOrgBurn(ctx, tx, org)
	if err != nil {
		return CreditAccount{}, err
	}
	out.FloorMicros = CreditFloor(out.Regime, burn.total(), creditLimit)
	err = tx.QueryRow(ctx, `
SELECT COALESCE(sum(amount_micros),0)::bigint, count(*) FILTER (WHERE kind='charge' AND status='charged'), COALESCE(sum(characters) FILTER (WHERE kind='charge' AND status='charged'),0)::bigint
FROM app_org_credit_entries
WHERE org_id=$1 AND kind IN ('charge','compute','session') AND created_at>=date_trunc('month', clock_timestamp() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`, org).
		Scan(&out.MonthSpentMicros, &out.MonthRequests, &out.MonthCharacters)
	return out, err
}

// actorLabel is how a charge names its caller: the key's name, or "Console playground".
func actorLabel(ctx context.Context, tx pgx.Tx, actor orgActor) (string, error) {
	if actor.kind != "service_key" {
		return "Console playground", nil
	}
	var name string
	err := tx.QueryRow(ctx, `SELECT name FROM app_org_service_keys WHERE key_id=$1`, actor.id).Scan(&name)
	return name, err
}

func newHoldID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return "hld_" + hex.EncodeToString(b[:])
}
