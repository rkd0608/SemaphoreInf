package appdir

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// Replica states (ADR-057). Only "ready" admits sessions.
const (
	StateStarting  = "starting"
	StateReady     = "ready"
	StateDraining  = "draining"
	StateRecycling = "recycling"
	StateFailed    = "failed"
	StateRetiring  = "retiring"
	StateLost      = "lost"
	StateRemoved   = "removed"
)

// AddReplica records a new allocation as starting, owned by the agent's current epoch.
func (s *Store) AddReplica(ctx context.Context, m Member, r Replica, restartAfterSession bool) error {
	if m.Kind != KindAgent || r.ID == "" || r.App == "" || r.SpecSHA256 == "" || r.Endpoint == "" || r.Capacity < 1 {
		return errors.New("appdir: invalid replica")
	}
	return s.inTx(ctx, m, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO app_replicas (replica_id, app, spec_sha256, agent_id, agent_epoch, endpoint, capacity, restart_after_session, state)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'starting')`,
			r.ID, r.App, r.SpecSHA256, m.ID, m.Epoch, r.Endpoint, r.Capacity, restartAfterSession)
		return err
	})
}

// Transition moves one of the agent's own replicas from one state to another. Entering
// recycling requires an empty replica; leaving recycling for ready bumps the generation so a
// session pinned to the previous instance can never be confused with the new one.
func (s *Store) Transition(ctx context.Context, m Member, replicaID, from, to string) error {
	if !validTransition(from, to) {
		return errors.New("appdir: invalid replica transition " + from + "->" + to)
	}
	return s.inTx(ctx, m, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE app_replicas
SET state=$5, updated_at=now(),
    generation = generation + CASE WHEN $4='recycling' AND $5='ready' THEN 1 ELSE 0 END,
    -- Only the replica's own agent epoch reaches this update: it closed the replica itself.
    stop_confirmed = stop_confirmed OR $5='removed'
WHERE replica_id=$1 AND agent_id=$2 AND agent_epoch=$3 AND state=$4
  AND ($5 NOT IN ('recycling','removed') OR held = 0)
  AND ($5 NOT IN ('ready','recycling') OR NOT EXISTS (
    SELECT 1 FROM app_allocations WHERE allocation_id=$2 AND release_requested_at IS NOT NULL
  ))`, replicaID, m.ID, m.Epoch, from, to)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrStateConflict
		}
		return nil
	})
}

func validTransition(from, to string) bool {
	switch from + ">" + to {
	case "starting>ready", "starting>failed",
		"ready>draining", "ready>failed", "ready>removed",
		"draining>recycling", "draining>failed", "draining>removed",
		"recycling>ready", "recycling>failed",
		"failed>removed":
		return true
	}
	return false
}

// Replicas lists the agent's own replicas at its current epoch. Current is false once the app
// was deleted or redeployed with another digest: the agent retires such a replica when empty.
func (s *Store) Replicas(ctx context.Context, m Member) ([]Replica, error) {
	rows, err := s.pool.Query(ctx, `
SELECT r.replica_id, r.app, r.spec_sha256, r.endpoint, r.state, r.capacity, r.held, r.generation,
       COALESCE(g.state = 'active' AND g.spec_sha256 = r.spec_sha256, false)
FROM app_replicas r LEFT JOIN app_registry g ON g.app = r.app
WHERE r.agent_id=$1 AND r.agent_epoch=$2 ORDER BY r.replica_id`, m.ID, m.Epoch)
	return collectReplicas(rows, err)
}

func collectReplicas(rows pgx.Rows, err error) ([]Replica, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Replica
	for rows.Next() {
		var r Replica
		if err := rows.Scan(&r.ID, &r.App, &r.SpecSHA256, &r.Endpoint, &r.State, &r.Capacity, &r.Held, &r.Generation, &r.Current); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Slot is one agent allocation unit: a fixed port and an operator-assigned GPU set.
type Slot struct {
	GPUType  string
	GPUCount int
	// SpecSHA256, when set, restricts the slot to that exact app version: a contained agent
	// runs inside a container the provider allocated for one image and spec.
	SpecSHA256 string
}

// ClaimReplica places one replica on a free slot. It picks an active app whose GPU request
// matches the slot exactly and which has fewer live replicas at its current digest than it
// wants (max(min_warm, 1) in S3). Locking the registry row stops two agents over-provisioning.
func (s *Store) ClaimReplica(ctx context.Context, m Member, slot Slot, build func(AppRecord) (Replica, bool, error)) (AppRecord, Replica, bool, error) {
	var rec AppRecord
	var r Replica
	claimed := false
	err := s.inTx(ctx, m, func(tx pgx.Tx) error {
		var err error
		rec, err = scanApp(tx.QueryRow(ctx, `
SELECT `+appColumns+` FROM app_registry g
WHERE g.state='active'
  AND left(g.tenant_id,4)<>'org_'
  AND COALESCE((g.spec->'gpu'->>'count')::int, 0) = $1
  AND ($1 = 0 OR g.spec->'gpu'->>'type' = $2)
  AND ($3 = '' OR g.spec_sha256 = $3)
  AND (SELECT count(*) FROM app_replicas r
       WHERE r.app=g.app AND r.spec_sha256=g.spec_sha256
         AND r.state IN ('starting','ready','draining','recycling'))
      < CASE WHEN $3 <> ''
             -- A version-bound (allocated) agent exists because the scaler wanted it, so it may
             -- fill up to max_replicas; generic agents keep the min_warm placement cap (S3).
             THEN COALESCE((g.spec->'scaling'->>'max_replicas')::int, 1)
             ELSE GREATEST(COALESCE((g.spec->'scaling'->>'min_warm')::int, 0), 1) END
ORDER BY g.updated_at, g.app
LIMIT 1
FOR UPDATE OF g SKIP LOCKED`, slot.GPUCount, slot.GPUType, slot.SpecSHA256))
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		var restart bool
		r, restart, err = build(rec)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
INSERT INTO app_replicas (replica_id, app, spec_sha256, agent_id, agent_epoch, endpoint, capacity, restart_after_session, state, ice_address)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'starting',NULLIF($9,''))`,
			r.ID, rec.App, rec.SpecSHA256, m.ID, m.Epoch, r.Endpoint, r.Capacity, restart, r.ICEAddress)
		claimed = err == nil
		return err
	})
	return rec, r, claimed, err
}
