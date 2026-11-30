package appdir

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	capacitySessionLimit = 1000
	capacityReplicaLimit = 256
	capacityEventLimit   = 10000
)

// CapacityEvidence is a bounded read-only, single-MVCC-snapshot operator observation.
// Events retain earlier worker epochs. Truncated data must never qualify a readiness join.
type CapacityEvidence struct {
	SchemaVersion int               `json:"schema_version"`
	Organization  string            `json:"organization"`
	App           string            `json:"app"`
	AppID         string            `json:"app_id"`
	RevisionID    string            `json:"revision_id"`
	SpecSHA256    string            `json:"spec_sha256"`
	ObservedAt    time.Time         `json:"observed_at"`
	From          time.Time         `json:"from"`
	To            time.Time         `json:"to"`
	Sessions      []CapacitySession `json:"sessions"`
	Replicas      []CapacityReplica `json:"replicas"`
	Events        []CapacityEvent   `json:"events"`
	Truncated     bool              `json:"truncated"`
}

// CapacitySession carries immutable admission pins, never the replica's current generation.
type CapacitySession struct {
	SessionID    string     `json:"session_id"`
	RevisionID   string     `json:"revision_id"`
	ReplicaID    string     `json:"replica_id"`
	AllocationID string     `json:"allocation_id"`
	Generation   int64      `json:"generation"`
	State        string     `json:"state"`
	AdmittedAt   time.Time  `json:"admitted_at"`
	StartedAt    *time.Time `json:"started_at,omitempty"`
	EndedAt      *time.Time `json:"ended_at,omitempty"`
}

type CapacityReplica struct {
	ReplicaID          string `json:"replica_id"`
	RevisionID         string `json:"revision_id"`
	AgentID            string `json:"agent_id"`
	AgentEpoch         int64  `json:"agent_epoch"`
	Generation         int64  `json:"generation"`
	State              string `json:"state"`
	Capacity           int    `json:"capacity"`
	Held               int    `json:"held"`
	GatewayPathHealthy bool   `json:"gateway_path_healthy"`
	LeaseLive          bool   `json:"lease_live"`
}

type CapacityEvent struct {
	Sequence   int64     `json:"seq"`
	ReplicaID  string    `json:"replica_id"`
	AgentEpoch int64     `json:"agent_epoch"`
	Generation int64     `json:"generation"`
	Kind       string    `json:"kind"`
	Name       string    `json:"name"`
	At         time.Time `json:"at"`
}

func validCapacityWindow(org, app string, from, to time.Time) bool {
	return len(org) > 0 && len(org) <= 128 && len(app) > 0 && len(app) <= 128 &&
		!from.IsZero() && !to.IsZero() && from.Before(to) && to.Sub(from) <= 24*time.Hour
}

// ReadCapacityEvidence reads fixed identifiers and lifecycle codes, with no app payloads,
// credentials, command/env fields or provider error strings. It does not acquire admission
// locks, mutate a lease or run a provider operation. Only the operator route exposes it.
func (s *Store) ReadCapacityEvidence(ctx context.Context, org, app string, from, to time.Time) (CapacityEvidence, error) {
	if !validCapacityWindow(org, app, from, to) {
		return CapacityEvidence{}, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return CapacityEvidence{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	out := CapacityEvidence{SchemaVersion: 1, Organization: org, App: app, From: from.UTC(), To: to.UTC(), Sessions: []CapacitySession{}, Replicas: []CapacityReplica{}, Events: []CapacityEvent{}}
	err = tx.QueryRow(ctx, `SELECT g.app_id,v.revision_id,v.spec_sha256,clock_timestamp()
FROM app_registry g JOIN app_org_revision_state a ON a.org_id=g.tenant_id AND a.app=g.app
JOIN app_org_revisions v ON v.org_id=a.org_id AND v.app=a.app AND v.revision_id=a.active_revision_id
WHERE g.tenant_id=$1 AND g.app=$2 AND g.state<>'deleted'`, org, app).Scan(&out.AppID, &out.RevisionID, &out.SpecSHA256, &out.ObservedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return CapacityEvidence{}, ErrNotFound
	}
	if err != nil {
		return CapacityEvidence{}, err
	}
	rows, err := tx.Query(ctx, `SELECT s.session_id,COALESCE(s.org_revision_id,''),s.replica_id,COALESCE(s.allocation_id,''),
s.generation,s.state,s.admitted_at,s.started_at,s.ended_at FROM app_sessions s
WHERE s.tenant_id=$1 AND s.app=$2 AND s.admitted_at>=`+incarnationStart("$1", "$2")+`
 AND s.admitted_at<=LEAST($4::timestamptz,$5::timestamptz) AND (s.ended_at IS NULL OR s.ended_at>=$3)
ORDER BY s.admitted_at,s.session_id LIMIT $6`, org, app, from, to, out.ObservedAt, capacitySessionLimit+1)
	if err != nil {
		return CapacityEvidence{}, err
	}
	out.Sessions, err = pgx.CollectRows(rows, pgx.RowToStructByPos[CapacitySession])
	if err != nil {
		return CapacityEvidence{}, err
	}
	if len(out.Sessions) > capacitySessionLimit {
		out.Truncated = true
		out.Sessions = out.Sessions[:capacitySessionLimit]
	}
	rows, err = tx.Query(ctx, `SELECT r.replica_id,COALESCE(r.org_revision_id,''),r.agent_id,r.agent_epoch,r.generation,r.state,r.capacity,r.held,
COALESCE(r.gateway_path_generation=r.generation,false),COALESCE(m.expires_at>$3,false)
FROM app_replicas r JOIN app_org_revisions v ON v.revision_id=r.org_revision_id AND v.app=r.app
LEFT JOIN app_members m ON m.member_id=r.agent_id AND m.epoch=r.agent_epoch
WHERE v.org_id=$1 AND v.app=$2 AND v.created_at>=`+incarnationStart("$1", "$2")+`
ORDER BY r.replica_id LIMIT $4`, org, app, out.ObservedAt, capacityReplicaLimit+1)
	if err != nil {
		return CapacityEvidence{}, err
	}
	out.Replicas, err = pgx.CollectRows(rows, pgx.RowToStructByPos[CapacityReplica])
	if err != nil {
		return CapacityEvidence{}, err
	}
	if len(out.Replicas) > capacityReplicaLimit {
		out.Truncated = true
		out.Replicas = out.Replicas[:capacityReplicaLimit]
	}
	ids := make([]string, 0, len(out.Replicas))
	for _, r := range out.Replicas {
		ids = append(ids, r.ReplicaID)
	}
	// Deliberately read all retained epochs, not replicaTimelines' current-epoch view.
	rows, err = tx.Query(ctx, `SELECT seq,replica_id,agent_epoch,generation,kind,name,at
FROM app_replica_timeline WHERE replica_id=ANY($1) AND at<=LEAST($2::timestamptz,$3::timestamptz)
ORDER BY seq LIMIT $4`, ids, to, out.ObservedAt, capacityEventLimit+1)
	if err != nil {
		return CapacityEvidence{}, err
	}
	out.Events, err = pgx.CollectRows(rows, pgx.RowToStructByPos[CapacityEvent])
	if err != nil {
		return CapacityEvidence{}, err
	}
	if len(out.Events) > capacityEventLimit {
		out.Truncated = true
		out.Events = out.Events[:capacityEventLimit]
	}
	if out.Sessions == nil {
		out.Sessions = []CapacitySession{}
	}
	if out.Replicas == nil {
		out.Replicas = []CapacityReplica{}
	}
	if out.Events == nil {
		out.Events = []CapacityEvent{}
	}
	return out, tx.Commit(ctx)
}
