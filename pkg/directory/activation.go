package directory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/admission"
	"github.com/semaphoreinf/platform/pkg/placement"
)

var (
	ErrFleetRevision       = errors.New("directory: fleet revision changed")
	ErrActivationConflict  = errors.New("directory: session create conflicts with existing identity")
	ErrSessionClosed       = errors.New("directory: session is closed")
	ErrManagedActivation   = errors.New("directory: managed ownership requires activation transaction")
	ErrExecutionNotStopped = errors.New("directory: execution stop confirmation required")
)

// ActivationRequest comes from trusted control-plane policy, never directly from a client.
// SessionID is the idempotency identity and cannot be reused. Expected fleet revision is
// supplied separately so an identical retry can discover a committed result after a lost reply.
type ActivationRequest struct {
	Placement                                         placement.Request
	TenantID, ModelRevision, SLOProfile, MemoryPolicy string
	PriceListVersion                                  int32
	OwnerAgent, OwnerRunner                           string
}

type ActivationReceipt struct {
	Reservation   placement.Reservation
	Epoch         Epoch
	FleetRevision uint64
}

// ActivationIntent contains enough durable input to recover a launch after a restart.
// The reconciler must verify current lease authority before launching or adopting execution.
type ActivationIntent struct {
	Request ActivationRequest
	Receipt ActivationReceipt
}

// AdmissionError preserves the scheduler's reason code without provisioning a session.
type AdmissionError struct{ Reason admission.Reason }

func (e *AdmissionError) Error() string { return "directory: admission rejected: " + string(e.Reason) }

// SeedFleet provisions a single empty inventory once. It cannot overwrite existing capacity.
func (p *PgLedger) SeedFleet(ctx context.Context, fleet placement.FleetSnapshot) error {
	if len(fleet.Reservations) != 0 {
		return errors.New("directory: seed must be empty")
	}
	for _, host := range fleet.Hosts {
		if host.ReservedBytes != 0 || len(host.Engines) != 0 || host.Exclusive {
			return errors.New("directory: seed must be empty")
		}
	}
	if _, err := placement.Schedule(fleet, nil, nil); err != nil {
		return err
	}
	data, err := json.Marshal(fleet)
	if err != nil {
		return err
	}
	_, err = p.pool.Exec(ctx, `INSERT INTO activation_fleet (snapshot) VALUES ($1)`, data)
	return err
}

// Fleet returns a detached value snapshot; a caller must handle ErrFleetRevision on activation.
func (p *PgLedger) Fleet(ctx context.Context) (placement.FleetSnapshot, error) {
	var data []byte
	if err := p.pool.QueryRow(ctx, `SELECT snapshot FROM activation_fleet WHERE singleton`).Scan(&data); err != nil {
		return placement.FleetSnapshot{}, err
	}
	var fleet placement.FleetSnapshot
	err := json.Unmarshal(data, &fleet)
	return fleet, err
}

func lockFleet(ctx context.Context, tx pgx.Tx) (placement.FleetSnapshot, error) {
	var data []byte
	if err := tx.QueryRow(ctx, `SELECT snapshot FROM activation_fleet WHERE singleton FOR UPDATE`).Scan(&data); err != nil {
		return placement.FleetSnapshot{}, err
	}
	var fleet placement.FleetSnapshot
	err := json.Unmarshal(data, &fleet)
	return fleet, err
}

func saveFleet(ctx context.Context, tx pgx.Tx, fleet placement.FleetSnapshot) error {
	if fleet.Revision == math.MaxUint64 {
		return errors.New("directory: fleet revision exhausted")
	}
	fleet.Revision++
	if _, err := placement.Schedule(fleet, nil, nil); err != nil {
		return err
	}
	data, err := json.Marshal(fleet)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE activation_fleet SET snapshot=$1 WHERE singleton`, data)
	return err
}

// Activate atomically reserves capacity and publishes epoch 1 plus RESERVED launch intent.
// Only after success may the caller launch a runner. On uncertain commit, retry identically.
func (p *PgLedger) Activate(ctx context.Context, expectedRevision uint64, req ActivationRequest, profiles map[string]admission.Profile, now time.Time) (ActivationReceipt, error) {
	if req.Placement.SessionID == "" || req.TenantID == "" || req.ModelRevision == "" || req.SLOProfile == "" || req.MemoryPolicy == "" || req.PriceListVersion <= 0 || req.OwnerAgent == "" || req.OwnerRunner == "" || now.IsZero() || p.ttl <= 0 {
		return ActivationReceipt{}, &AdmissionError{Reason: admission.InvalidRequest}
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return ActivationReceipt{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	fleet, err := lockFleet(ctx, tx)
	if err != nil {
		return ActivationReceipt{}, err
	}
	var oldRequest, oldReceipt []byte
	var status string
	err = tx.QueryRow(ctx, `SELECT activation_request, activation_receipt, status FROM sessions WHERE id=$1 FOR UPDATE`, req.Placement.SessionID).Scan(&oldRequest, &oldReceipt, &status)
	if err == nil {
		var old ActivationRequest
		var receipt ActivationReceipt
		if len(oldRequest) == 0 || json.Unmarshal(oldRequest, &old) != nil || old != req {
			return ActivationReceipt{}, ErrActivationConflict
		}
		if status == "CLOSED" {
			return ActivationReceipt{}, ErrSessionClosed
		}
		if err := json.Unmarshal(oldReceipt, &receipt); err != nil {
			return ActivationReceipt{}, err
		}
		// Returning a receipt does not refresh its lease or imply permission to start expired work.
		return receipt, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return ActivationReceipt{}, err
	}
	if fleet.Revision != expectedRevision {
		return ActivationReceipt{}, ErrFleetRevision
	}
	plan, err := placement.Schedule(fleet, profiles, []placement.Request{req.Placement})
	if err != nil {
		return ActivationReceipt{}, err
	}
	decision := plan.Decisions[0]
	if decision.Reason != admission.Allowed {
		return ActivationReceipt{}, &AdmissionError{Reason: decision.Reason}
	}
	if fleet.Revision == math.MaxUint64 {
		return ActivationReceipt{}, errors.New("directory: fleet revision exhausted")
	}
	receipt := ActivationReceipt{Reservation: decision.Reservation, FleetRevision: fleet.Revision + 1, Epoch: Epoch{SessionID: req.Placement.SessionID, Epoch: 1, OwnerAgent: req.OwnerAgent, OwnerRunner: req.OwnerRunner, Reason: ReasonSessionCreate, LeasedAt: now, ExpiresAt: now.Add(p.ttl)}}
	requestData, err := json.Marshal(req)
	if err != nil {
		return ActivationReceipt{}, err
	}
	receiptData, err := json.Marshal(receipt)
	if err != nil {
		return ActivationReceipt{}, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO sessions (id,tenant_id,model_revision,slo_profile,memory_policy,price_list_version,status,activation_request,activation_receipt) VALUES ($1,$2,$3,$4,$5,$6,'RESERVED',$7,$8)`, req.Placement.SessionID, req.TenantID, req.ModelRevision, req.SLOProfile, req.MemoryPolicy, req.PriceListVersion, requestData, receiptData)
	if isUniqueViolation(err) {
		return ActivationReceipt{}, ErrActivationConflict
	}
	if err != nil {
		return ActivationReceipt{}, err
	}
	var epoch int64
	var a, r, reason string
	var leased, expires time.Time
	err = tx.QueryRow(ctx, insertEpochSQL, req.Placement.SessionID, 0, req.OwnerAgent, req.OwnerRunner, string(ReasonSessionCreate), now, p.ttl.Seconds()).Scan(&epoch, &a, &r, &reason, &leased, &expires)
	if err != nil {
		return ActivationReceipt{}, err
	}
	if err = saveFleet(ctx, tx, plan.Next); err != nil {
		return ActivationReceipt{}, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO session_events (session_id,kind,reason) VALUES ($1,'RESERVED','capacity_and_epoch_committed')`, req.Placement.SessionID); err != nil {
		return ActivationReceipt{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return ActivationReceipt{}, err
	}
	return receipt, nil
}

// MarkActive is an idempotent readiness ACK from the trusted agent, not from an API client.
func (p *PgLedger) MarkActive(ctx context.Context, sessionID, tenantID, runner string, epoch uint64, now time.Time) error {
	tag, err := p.pool.Exec(ctx, `UPDATE sessions SET status='ACTIVE' WHERE id=$1 AND tenant_id=$2 AND activation_request IS NOT NULL AND status IN ('RESERVED','ACTIVE','RECOVERING') AND EXISTS (SELECT 1 FROM session_epochs e WHERE e.session_id=$1 AND e.lease_epoch=$3 AND e.owner_runner=$4 AND e.expires_at>$5 AND e.lease_epoch=(SELECT MAX(lease_epoch) FROM session_epochs WHERE session_id=$1))`, sessionID, tenantID, epoch, runner, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrNotOwner
	}
	return nil
}

// PendingActivations exposes durable launch intent for recovery after a control-plane restart.
// An expired receipt must not be launched; it still holds capacity until execution is fenced/stopped.
func (p *PgLedger) PendingActivations(ctx context.Context) ([]ActivationIntent, error) {
	rows, err := p.pool.Query(ctx, `SELECT activation_request,activation_receipt FROM sessions WHERE status='RESERVED' AND activation_request IS NOT NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ActivationIntent
	for rows.Next() {
		var requestData, data []byte
		if err = rows.Scan(&requestData, &data); err != nil {
			return nil, err
		}
		var receipt ActivationReceipt
		if err = json.Unmarshal(data, &receipt); err != nil {
			return nil, err
		}
		var req ActivationRequest
		if err = json.Unmarshal(requestData, &req); err != nil {
			return nil, err
		}
		out = append(out, ActivationIntent{Request: req, Receipt: receipt})
	}
	return out, rows.Err()
}

// Release closes an exact ownership generation after execution stop is confirmed by the agent.
// This internal primitive does not itself kill a process or verify a provider stop operation.
func (p *PgLedger) Release(ctx context.Context, sessionID, tenantID, runner string, epoch uint64, executionStopped bool, now time.Time) error {
	if !executionStopped {
		return ErrExecutionNotStopped
	}
	if now.IsZero() {
		return errors.New("directory: release time required")
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	fleet, err := lockFleet(ctx, tx)
	if err != nil {
		return err
	}
	var receiptData []byte
	var tenant, status string
	err = tx.QueryRow(ctx, `SELECT tenant_id,status,activation_receipt FROM sessions WHERE id=$1 FOR UPDATE`, sessionID).Scan(&tenant, &status, &receiptData)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrUnknownSession
	}
	if err != nil {
		return err
	}
	if tenant != tenantID || len(receiptData) == 0 {
		return ErrNotOwner
	}
	var receipt ActivationReceipt
	if err = json.Unmarshal(receiptData, &receipt); err != nil {
		return err
	}
	if receipt.Epoch.Epoch != epoch || receipt.Epoch.OwnerRunner != runner {
		return ErrNotOwner
	}
	if status == "CLOSED" {
		return nil
	}
	var current uint64
	if err = tx.QueryRow(ctx, `SELECT MAX(lease_epoch) FROM session_epochs WHERE session_id=$1`, sessionID).Scan(&current); err != nil {
		return err
	}
	if current != epoch {
		return ErrNotOwner
	}
	if err = removeReservation(&fleet, sessionID); err != nil {
		return err
	}
	if err = saveFleet(ctx, tx, fleet); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE session_epochs SET expires_at=LEAST(expires_at,$3) WHERE session_id=$1 AND lease_epoch=$2`, sessionID, epoch, now)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE sessions SET status='CLOSED' WHERE id=$1`, sessionID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO session_events (session_id,kind,reason) VALUES ($1,'CLOSED','execution_stopped_capacity_released')`, sessionID)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func removeReservation(fleet *placement.FleetSnapshot, sessionID string) error {
	index := -1
	for i, r := range fleet.Reservations {
		if r.SessionID == sessionID {
			index = i
			break
		}
	}
	if index < 0 {
		return fmt.Errorf("directory: missing reservation for %s", sessionID)
	}
	r := fleet.Reservations[index]
	fleet.Reservations = append(fleet.Reservations[:index], fleet.Reservations[index+1:]...)
	for hi := range fleet.Hosts {
		host := &fleet.Hosts[hi]
		if host.ID != r.HostID {
			continue
		}
		if r.EngineID == "" {
			if r.Bytes > host.ReservedBytes {
				return errors.New("directory: invalid process budget")
			}
			host.ReservedBytes -= r.Bytes
			host.Exclusive = false
			return nil
		}
		for ei := range host.Engines {
			engine := &host.Engines[ei]
			if engine.ID != r.EngineID {
				continue
			}
			if engine.ActiveSessions == 0 {
				return errors.New("directory: invalid engine slots")
			}
			engine.ActiveSessions--
			if engine.ActiveSessions == 0 {
				if engine.BudgetBytes > host.ReservedBytes {
					return errors.New("directory: invalid engine budget")
				}
				host.ReservedBytes -= engine.BudgetBytes
				host.Engines = append(host.Engines[:ei], host.Engines[ei+1:]...)
				return nil
			}
			if r.Bytes > 0 {
				for i := range fleet.Reservations {
					if fleet.Reservations[i].EngineID == r.EngineID {
						fleet.Reservations[i].Bytes = r.Bytes
						return nil
					}
				}
				return errors.New("directory: missing engine survivor")
			}
			return nil
		}
	}
	return errors.New("directory: reservation target missing")
}
