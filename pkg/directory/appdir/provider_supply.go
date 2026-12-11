package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/semaphoreinf/platform/pkg/provisioning"
)

var errProviderSupplyPending = errors.New("provider supply not ready")
var errProviderInventoryPending = errors.New("provider inventory not fresh")

func (s *Store) RecordProviderSupply(ctx context.Context, member Member, snapshot provisioning.Snapshot) error {
	if member.Kind != KindController || snapshot.Scope.Epoch != member.Epoch || !snapshot.Scope.Valid() || snapshot.Version != provisioning.Version || snapshot.Facts.Validate() != nil || !snapshot.ExpiresAt.After(snapshot.ObservedAt) || snapshot.ExpiresAt.Sub(snapshot.ObservedAt) > 5*time.Minute {
		return ErrInvalid
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	return s.inTx(ctx, member, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO app_provider_supply (member_id,placement,member_epoch,observed_at,expires_at,snapshot) VALUES ($1,$2,$3,$4,$5,$6)
ON CONFLICT (member_id,placement) DO UPDATE SET member_epoch=EXCLUDED.member_epoch,observed_at=EXCLUDED.observed_at,expires_at=EXCLUDED.expires_at,snapshot=EXCLUDED.snapshot
WHERE app_provider_supply.member_epoch < EXCLUDED.member_epoch OR (app_provider_supply.member_epoch=EXCLUDED.member_epoch AND app_provider_supply.observed_at<=EXCLUDED.observed_at)`, member.ID, snapshot.Scope.Placement, member.Epoch, snapshot.ObservedAt, snapshot.ExpiresAt, raw)
		return err
	})
}

type ProviderSupplyDiagnostic struct {
	Controller string                `json:"controller"`
	Snapshot   provisioning.Snapshot `json:"snapshot"`
	Reason     string                `json:"reason"`
}

// ReadProviderSupply is operator-only, bounded, and recomputes expiry and lease liveness.
func (s *Store) ReadProviderSupply(ctx context.Context) ([]ProviderSupplyDiagnostic, error) {
	rows, err := s.pool.Query(ctx, `SELECT p.member_id,p.snapshot,(m.epoch=p.member_epoch AND m.expires_at>now()),now() FROM app_provider_supply p JOIN app_members m ON m.member_id=p.member_id ORDER BY p.member_id,p.placement LIMIT 257`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ProviderSupplyDiagnostic{}
	for rows.Next() {
		var d ProviderSupplyDiagnostic
		var raw []byte
		var live bool
		var now time.Time
		if err := rows.Scan(&d.Controller, &raw, &live, &now); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &d.Snapshot); err != nil {
			return nil, err
		}
		d.Reason = d.Snapshot.Reason(d.Snapshot.Scope, now)
		if !live {
			d.Reason = "controller_fenced"
		}
		out = append(out, d)
		if len(out) > 256 {
			return nil, errors.New("provider supply diagnostic bound exceeded")
		}
	}
	return out, rows.Err()
}
