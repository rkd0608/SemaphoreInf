package appdir

import (
	"context"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// settleGatewaySessions ends open sessions owned by gateways matched by where (alias s for the
// session, m for its gateway member). Usage is billed to the gateway's last confirmed renewal,
// and a replica that may have been touched is drained. One statement keeps it atomic.
func settleGatewaySessions(ctx context.Context, tx pgx.Tx, reason, where string, args ...any) (int, error) {
	args = append([]any{reason}, args...)
	var n int
	err := tx.QueryRow(ctx, `
WITH ended AS (
  UPDATE app_sessions s
  SET state='ended', end_reason=CASE
        WHEN s.detached_until IS NOT NULL AND s.end_requested_at<=s.detached_until THEN '`+appcontrol.EndedByOrg+`'
        WHEN s.detached_until=s.resident_expires_at AND $1='`+appcontrol.ResidentGraceExpired+`' THEN 'max_duration'
        WHEN s.end_requested_at IS NOT NULL AND $1 IN ('attach_timeout','handshake_timeout') THEN '`+appcontrol.EndedByOrg+`'
        ELSE $1 END,
      ended_at = GREATEST(COALESCE(s.started_at, s.admitted_at),
        CASE WHEN s.detached_until IS NOT NULL THEN LEAST(s.detached_until,s.end_requested_at)
             ELSE LEAST(now(), m.renewed_at, s.reattach_until) END),
      detached_until=NULL,reattach_until=NULL
  FROM app_members m
  WHERE m.member_id = s.gateway_id AND s.state <> 'ended' AND (`+where+`)
  RETURNING s.session_id, s.tenant_id, s.app, s.replica_id, s.started_at, s.ended_at, s.end_reason, s.upstream_touched
), per_replica AS (
  SELECT replica_id, count(*)::int AS n, bool_or(upstream_touched) AS touched FROM ended GROUP BY replica_id
), replicas AS (
  UPDATE app_replicas r
  SET held = r.held - p.n,
      state = CASE WHEN p.touched AND r.state = 'ready' THEN 'draining' ELSE r.state END,
      updated_at = now()
  FROM per_replica p
  WHERE r.replica_id = p.replica_id AND r.state NOT IN ('lost','removed')
  RETURNING 1
), usage AS (
  INSERT INTO app_usage (session_id, tenant_id, app, replica_id, started_at, ended_at, session_minutes, reason)
  SELECT session_id, tenant_id, app, replica_id, started_at, ended_at,
         EXTRACT(EPOCH FROM (ended_at - started_at)) / 60.0, end_reason
  FROM ended WHERE started_at IS NOT NULL
  ON CONFLICT (session_id) DO NOTHING
  RETURNING 1
)
SELECT (SELECT count(*)::int FROM ended) + 0 * (SELECT count(*) FROM replicas) + 0 * (SELECT count(*) FROM usage)`, args...).Scan(&n)
	return n, err
}

// settleAgentReplicas fences replicas matched by where (alias r for the replica, a for its agent
// member): their open sessions end as replica_lost, billed to the agent's last renewal, and the
// replicas become lost with nothing held. A lost replica is never admitted to again.
func settleAgentReplicas(ctx context.Context, tx pgx.Tx, where string, args ...any) (sessions, replicas int, err error) {
	return settleAgentReplicasAs(ctx, tx, "replica_lost", where, args...)
}

// settleAgentReplicasAs is settleAgentReplicas with the sessions' end reason given; the reason is
// bound after where's own arguments.
func settleAgentReplicasAs(ctx context.Context, tx pgx.Tx, reason, where string, args ...any) (sessions, replicas int, err error) {
	ended := append(slices.Clone(args), reason)
	err = tx.QueryRow(ctx, `
WITH ended AS (
  UPDATE app_sessions s
  SET state='ended', end_reason=$`+strconv.Itoa(len(ended))+`::text,
      ended_at = GREATEST(COALESCE(s.started_at, s.admitted_at),
        LEAST(now(), a.renewed_at, s.detached_until, s.reattach_until, CASE WHEN s.detached_until IS NOT NULL THEN s.end_requested_at END)),
      detached_until=NULL,reattach_until=NULL
  FROM app_replicas r JOIN app_members a ON a.member_id = r.agent_id
  WHERE s.replica_id = r.replica_id AND s.state <> 'ended' AND (`+where+`)
  RETURNING s.session_id, s.tenant_id, s.app, s.replica_id, s.started_at, s.ended_at, s.end_reason
), usage AS (
  INSERT INTO app_usage (session_id, tenant_id, app, replica_id, started_at, ended_at, session_minutes, reason)
  SELECT session_id, tenant_id, app, replica_id, started_at, ended_at,
         EXTRACT(EPOCH FROM (ended_at - started_at)) / 60.0, end_reason
  FROM ended WHERE started_at IS NOT NULL
  ON CONFLICT (session_id) DO NOTHING
  RETURNING 1
)
SELECT (SELECT count(*)::int FROM ended) + 0 * (SELECT count(*) FROM usage)`, ended...).Scan(&sessions)
	if err != nil {
		return 0, 0, err
	}
	tag, err := tx.Exec(ctx, `
UPDATE app_replicas r SET state='lost', held=0, updated_at=now()
FROM app_members a
WHERE a.member_id = r.agent_id AND r.state NOT IN ('lost','removed') AND (`+where+`)`, args...)
	if err != nil {
		return 0, 0, err
	}
	return sessions, int(tag.RowsAffected()), nil
}

// Sweep settles every lapsed member's leftovers. Any member may run it; it is idempotent.
// Agents are settled first so a session on a dead replica is billed once, as replica_lost.
func (s *Store) Sweep(ctx context.Context) (SweepResult, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SweepResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var result SweepResult
	// A lease lapsed within the outage grace may still revive: its sessions wait (they are
	// billed to the member's last renewal whenever they end here).
	grace := s.memberGrace.Seconds()
	result.ReplicaLost, result.ReplicasLost, err = settleAgentReplicas(ctx, tx,
		`r.agent_epoch <> a.epoch OR a.expires_at <= now() - make_interval(secs => $1::float8)`, grace)
	if err != nil {
		return SweepResult{}, err
	}
	result.GatewayLost, err = settleGatewaySessions(ctx, tx, "gateway_lost",
		`(s.gateway_epoch <> m.epoch OR m.expires_at <= now() - make_interval(secs => $2::float8)) AND s.detached_until IS NULL AND NOT `+unclaimedAttachment, grace)
	if err != nil {
		return SweepResult{}, err
	}
	return result, tx.Commit(ctx)
}
