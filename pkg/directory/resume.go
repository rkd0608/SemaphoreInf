package directory

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/placement"
)

// ResumeManaged advances resident ownership without changing capacity. Only the agent may
// finish RECOVERING after rebind ACK. Concurrent attempts at one expected epoch have one winner.
func (p *PgLedger) ResumeManaged(ctx context.Context, tenant, id string, expected uint64, agent, runner string, now time.Time) (Epoch, error) {
	if expected == 0 || expected >= math.MaxInt64 || now.IsZero() || p.ttl <= 0 {
		return Epoch{}, ErrNotOwner
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return Epoch{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	fleet, err := lockFleet(ctx, tx)
	if err != nil {
		return Epoch{}, err
	}
	if _, err = placement.Schedule(fleet, nil, nil); err != nil {
		return Epoch{}, err
	}
	var receiptData []byte
	var status string
	err = tx.QueryRow(ctx, `SELECT activation_receipt,status FROM sessions WHERE id=$1 AND tenant_id=$2 AND activation_request IS NOT NULL FOR UPDATE`, id, tenant).Scan(&receiptData, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return Epoch{}, ErrUnknownSession
	}
	if err != nil {
		return Epoch{}, err
	}
	var receipt ActivationReceipt
	if err = json.Unmarshal(receiptData, &receipt); err != nil {
		return Epoch{}, err
	}
	var cur Epoch
	cur.SessionID = id
	err = tx.QueryRow(ctx, currentSQL, id).Scan(&cur.Epoch, &cur.OwnerAgent, &cur.OwnerRunner, &cur.Reason, &cur.LeasedAt, &cur.ExpiresAt)
	if err != nil {
		return Epoch{}, err
	}
	if cur.Epoch != expected {
		return Epoch{}, &StaleEpochError{SessionID: id, Expected: expected, Current: cur.Epoch}
	}
	if status != "ACTIVE" || cur.ExpiredAt(now) || cur.OwnerAgent != agent || cur.OwnerRunner != runner || receipt.Epoch.Epoch != cur.Epoch {
		return Epoch{}, ErrNotOwner
	}
	reserved := false
	for _, r := range fleet.Reservations {
		if r.SessionID == id && r.HostID == receipt.Reservation.HostID && r.EngineID == receipt.Reservation.EngineID && r.ProfileKey == receipt.Reservation.ProfileKey {
			reserved = true
		}
	}
	if !reserved {
		return Epoch{}, errors.New("directory: resume reservation missing")
	}
	var next Epoch
	next.SessionID = id
	err = tx.QueryRow(ctx, insertEpochSQL, id, expected, agent, runner, string(ReasonClientResume), now, p.ttl.Seconds()).Scan(&next.Epoch, &next.OwnerAgent, &next.OwnerRunner, &next.Reason, &next.LeasedAt, &next.ExpiresAt)
	if err != nil {
		return Epoch{}, err
	}
	receipt.Epoch = next
	encoded, err := json.Marshal(receipt)
	if err != nil {
		return Epoch{}, err
	}
	if _, err = tx.Exec(ctx, `UPDATE sessions SET status='RECOVERING',activation_receipt=$2 WHERE id=$1`, id, encoded); err != nil {
		return Epoch{}, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO session_events (session_id,kind,reason) VALUES ($1,'RECOVERING','resident_resume_epoch_committed')`, id); err != nil {
		return Epoch{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return Epoch{}, err
	}
	return next, nil
}
