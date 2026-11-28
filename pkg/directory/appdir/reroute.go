package appdir

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// SuspectWindow is how long a dial failure keeps a replica out of admission when nothing
// clears the mark sooner (ADR-093). A passing gateway path probe clears it at once.
const SuspectWindow = 30 * time.Second

// replicaAdmittable excludes a replica marked suspect within SuspectWindow (alias r).
const replicaAdmittable = "(r.suspect_at IS NULL OR r.suspect_at < clock_timestamp() - interval '30 seconds')"

// ErrNotReroutable means the session cannot move: it is connected, ended, resident, already
// moved once, or no longer pinned to the replica the caller dialed.
var ErrNotReroutable = errors.New("appdir: session cannot be rerouted")

// ingressIdentityColumn selects a replica's mutual TLS identity; organization replicas may
// carry one (migration 0030).
func ingressIdentityColumn(orgApp bool) string {
	if orgApp {
		return "COALESCE(r.ingress_identity,'')"
	}
	return "''"
}

// pickReplica takes the least-held admittable replica of app $1 at spec $2 with a free slot.
// filter adds conditions over aliases r and ag; args continue from $3.
func pickReplica(ctx context.Context, tx pgx.Tx, a *Admission, ingressColumn, filter, lock string, args ...any) error {
	return tx.QueryRow(ctx, sqlPickReplica(ingressColumn, filter, lock), args...).
		Scan(&a.ReplicaID, &a.Endpoint, &a.Generation, &a.IngressIdentity, &a.ICEAddress)
}

func sqlPickReplica(ingressColumn, filter, lock string) string {
	return `
SELECT r.replica_id, r.endpoint, r.generation, ` + ingressColumn + `, COALESCE(r.ice_address,'')
FROM app_replicas r
JOIN app_members ag ON ag.member_id = r.agent_id AND ag.epoch = r.agent_epoch AND ag.expires_at > clock_timestamp()
WHERE r.app=$1 AND r.spec_sha256=$2 AND r.state='ready' AND r.held < r.capacity AND ` + replicaAdmittable + filter + `
ORDER BY r.held, r.replica_id
LIMIT 1
` + lock
}

// splitLeaseReplica parses the "replica:generation" form leaseFor writes.
func splitLeaseReplica(lease appcontrol.Lease) (string, int64, bool) {
	if lease.Ingress != nil {
		return lease.Ingress.Replica, lease.Ingress.Generation, lease.Ingress.Replica != ""
	}
	i := strings.LastIndexByte(lease.ReplicaID, ':')
	if i <= 0 {
		return "", 0, false
	}
	generation, err := strconv.ParseInt(lease.ReplicaID[i+1:], 10, 64)
	if err != nil || generation < 0 {
		return "", 0, false
	}
	return lease.ReplicaID[:i], generation, true
}

// markReplicaSuspect records a failed dial against exactly the replica generation dialed. A
// replica behind an ingress also loses its passing gateway path probe, so it is admitted again
// only after a probe that started after this mark passes.
func (s *Store) markReplicaSuspect(ctx context.Context, m Member, replica string, generation int64, reason string) (bool, error) {
	if replica == "" || !appcontrol.ValidSuspectReason(reason) {
		return false, errors.New("appdir: invalid suspect report")
	}
	marked := false
	err := s.inTx(ctx, m, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE app_replicas SET suspect_at=clock_timestamp(), suspect_reason=$3, suspect_generation=generation,
  gateway_path_generation=CASE WHEN ingress_identity IS NOT NULL THEN NULL ELSE gateway_path_generation END,
  gateway_path_failure=CASE WHEN ingress_identity IS NOT NULL THEN $3 ELSE gateway_path_failure END
WHERE replica_id=$1 AND generation=$2 AND state NOT IN ('lost','removed')`, replica, generation, reason)
		marked = err == nil && tag.RowsAffected() == 1
		return err
	})
	return marked, err
}

// reroute moves a never-connected session off the replica its dial failed on (ADR-093). In one
// transaction the failed replica's slot is released (draining it, as incomplete setup does), a
// slot is taken on another admittable replica of the same spec and revision, and the session
// keeps its ID, grant, quota place and handshake clock. A session moves at most once.
func (s *Store) reroute(ctx context.Context, m Member, sessionID, replica string, generation int64) (Admission, error) {
	var a Admission
	err := s.inTx(ctx, m, func(tx pgx.Tx) error {
		var state, current, spec, revision string
		var currentGeneration int64
		var moved, endRequested, resident bool
		err := tx.QueryRow(ctx, `
SELECT s.tenant_id, s.app, s.state, s.replica_id, s.generation, s.rerouted_from IS NOT NULL,
  s.end_requested_at IS NOT NULL, s.attachment_epoch IS NOT NULL, r.spec_sha256
FROM app_sessions s JOIN app_replicas r ON r.replica_id=s.replica_id
WHERE s.session_id=$1 AND s.gateway_id=$2 AND s.gateway_epoch=$3
FOR UPDATE OF s`, sessionID, m.ID, m.Epoch).Scan(&a.TenantID, &a.App, &state, &current, &currentGeneration,
			&moved, &endRequested, &resident, &spec)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrFenced
		}
		if err != nil {
			return err
		}
		if state != "admitted" || moved || endRequested || resident || current != replica || currentGeneration != generation {
			return ErrNotReroutable
		}
		if err := servingForReroute(ctx, tx, a.TenantID, a.App); err != nil {
			return err
		}
		orgApp := strings.HasPrefix(a.TenantID, "org_")
		if orgApp {
			// Organization replicas belong to a revision (migration 0012): stay on the admitted one.
			if err := tx.QueryRow(ctx, `SELECT COALESCE(org_revision_id,'') FROM app_replicas WHERE replica_id=$1`, replica).Scan(&revision); err != nil {
				return err
			}
		}
		filter, args := " AND r.replica_id<>$3", []any{a.App, spec, replica}
		if revision != "" {
			filter += " AND r.org_revision_id=$4 AND " + replicaIngressReady
			args = append(args, revision)
		}
		err = pickReplica(ctx, tx, &a, ingressIdentityColumn(orgApp), filter, "FOR UPDATE OF r SKIP LOCKED FOR SHARE OF ag SKIP LOCKED", args...)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoCapacity
		}
		if err != nil {
			return err
		}
		// The failed dial may have reached the app, so the replica restarts (ADR-089).
		if _, err := tx.Exec(ctx, `
UPDATE app_replicas SET held=held-1, updated_at=now(), state=CASE WHEN state='ready' THEN 'draining' ELSE state END
WHERE replica_id=$1 AND state NOT IN ('lost','removed')`, replica); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE app_replicas SET held=held+1, updated_at=now() WHERE replica_id=$1`, a.ReplicaID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
UPDATE app_sessions SET replica_id=$2, generation=$3, upstream_touched=false, rerouted_from=$4
WHERE session_id=$1`, sessionID, a.ReplicaID, a.Generation, replica); err != nil {
			return err
		}
		if !orgApp {
			return nil
		}
		// A granted organization session is billed to the allocation that serves it.
		_, err = tx.Exec(ctx, `
UPDATE app_sessions s SET allocation_id=(
    SELECT al.allocation_id FROM app_allocations al JOIN app_replicas r ON r.agent_id=al.allocation_id
    WHERE r.replica_id=s.replica_id AND al.app=s.app AND al.spec_sha256=r.spec_sha256 AND al.state='running')
WHERE s.session_id=$1 AND s.allocation_id IS NOT NULL`, sessionID)
		return err
	})
	if err != nil {
		return Admission{}, err
	}
	a.SessionID = sessionID
	return a, nil
}

// servingForReroute rechecks that the app still admits: active for this tenant, and for an
// organization app neither paused nor suspended.
func servingForReroute(ctx context.Context, tx pgx.Tx, tenant, app string) error {
	var found bool
	err := tx.QueryRow(ctx, `
SELECT true FROM app_registry WHERE app=$1 AND tenant_id=$2 AND state='active' FOR SHARE`, app, tenant).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return errAppUnavailable
	}
	if err != nil || !strings.HasPrefix(tenant, "org_") {
		return err
	}
	var mode string
	err = tx.QueryRow(ctx, `
SELECT admission_mode FROM app_org_revision_state WHERE org_id=$1 AND app=$2`, tenant, app).Scan(&mode)
	if errors.Is(err, pgx.ErrNoRows) {
		return errAppUnavailable
	}
	if err != nil {
		return err
	}
	switch mode {
	case "paused":
		return appcontrol.ErrAppPaused
	case "suspended":
		return appcontrol.ErrAppSuspended
	}
	return nil
}

// suspectAllocation is a running allocation with a replica marked suspect recently.
type suspectAllocation struct{ id, ref string }

// suspectAllocations lists this cluster's running allocations whose current replica
// generation was marked suspect within the last two suspect windows.
func (s *Store) suspectAllocations(ctx context.Context, cluster string) ([]suspectAllocation, error) {
	rows, err := s.pool.Query(ctx, `
SELECT DISTINCT al.allocation_id, al.provider_ref
FROM app_allocations al JOIN app_replicas r ON r.agent_id=al.allocation_id
WHERE al.cluster=$1 AND al.state='running' AND al.provider_ref IS NOT NULL AND NOT al.orphan
  AND r.state NOT IN ('lost','removed') AND r.suspect_generation=r.generation
  AND r.suspect_at > clock_timestamp() - make_interval(secs => $2::float8)
ORDER BY al.allocation_id`, cluster, (2 * SuspectWindow).Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []suspectAllocation
	for rows.Next() {
		var a suspectAllocation
		if err := rows.Scan(&a.id, &a.ref); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// settleLostAllocation ends every open session on the allocation's replicas as replica_lost
// and marks the replicas lost, after the provider confirmed the machine no longer runs.
func (s *Store) settleLostAllocation(ctx context.Context, m Member, allocationID string) (int, error) {
	var replicas int
	err := s.inTx(ctx, m, func(tx pgx.Tx) error {
		var err error
		_, replicas, err = settleAgentReplicas(ctx, tx, `r.agent_id=$1`, allocationID)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("settle lost allocation %s: %w", allocationID, err)
	}
	return replicas, nil
}

// ReplicaUnreachable marks the lease's replica generation suspect after a dial that never
// reached the app (ADR-093). It reports whether a replica was marked.
func (g *Gateway) ReplicaUnreachable(ctx context.Context, lease appcontrol.Lease, reason string) (bool, error) {
	replica, generation, ok := splitLeaseReplica(lease)
	if !ok {
		return false, errors.New("appdir gateway: lease names no replica")
	}
	member, live := g.current()
	if !live {
		return false, ErrFenced
	}
	return g.cfg.Store.markReplicaSuspect(ctx, member, replica, generation, reason)
}

// rerouteRetry is how often a reroute looks again for a free replica.
const rerouteRetry = 100 * time.Millisecond

// Reroute moves a never-connected WebSocket session to another replica, waiting for a free
// one until ctx ends (the proxy bounds it by the handshake deadline). Resident and relayed
// sessions never move.
func (g *Gateway) Reroute(ctx context.Context, lease appcontrol.Lease) (appcontrol.Lease, error) {
	s, ok := g.session(lease.SessionID)
	if !ok || s.attachmentEpoch != 0 || lease.AttachmentEpoch != 0 {
		return appcontrol.Lease{}, ErrNotReroutable
	}
	g.mu.Lock()
	relayed := s.relayed
	g.mu.Unlock()
	if relayed {
		return appcontrol.Lease{}, ErrNotReroutable
	}
	replica, generation, ok := splitLeaseReplica(lease)
	if !ok {
		return appcontrol.Lease{}, ErrNotReroutable
	}
	for {
		a, err := g.cfg.Store.reroute(ctx, s.member, lease.SessionID, replica, generation)
		if err == nil {
			moved := leaseFor(a, lease.IdleTimeout, lease.MaxDuration)
			moved.PlaybackAccounting = lease.PlaybackAccounting
			return moved, nil
		}
		if !errors.Is(err, ErrNoCapacity) {
			return appcontrol.Lease{}, err
		}
		select {
		case <-ctx.Done():
			return appcontrol.Lease{}, fmt.Errorf("%w: %w", appcontrol.ErrCapacity, ctx.Err())
		case <-time.After(rerouteRetry):
		}
	}
}

// suspectInspectEvery bounds direct provider inspections of one suspect worker.
var suspectInspectEvery = 5 * time.Second

// ConfirmSuspects asks the provider directly about each running worker with a suspect
// replica. A worker the provider reports anything but pending or running, or authoritatively
// absent, has its replicas settled lost at once. A running worker keeps the mark for the gateway
// path probe to clear. Providers without direct inspection rely on the agent lease as before.
// It returns how many workers were confirmed lost.
func (a *Allocator) ConfirmSuspects(ctx context.Context) (int, error) {
	inspector, ok := a.cfg.Provider.(Inspector)
	if !ok {
		return 0, nil
	}
	suspects, err := a.cfg.Store.suspectAllocations(ctx, a.cfg.Cluster)
	if err != nil {
		return 0, fmt.Errorf("list suspect workers: %w", err)
	}
	now := time.Now()
	a.suspectMu.Lock()
	if a.suspectChecked == nil {
		a.suspectChecked = map[string]time.Time{}
	}
	due := make([]suspectAllocation, 0, len(suspects))
	listed := make(map[string]bool, len(suspects))
	for _, s := range suspects {
		listed[s.id] = true
		if now.Sub(a.suspectChecked[s.id]) >= suspectInspectEvery {
			a.suspectChecked[s.id] = now
			due = append(due, s)
		}
	}
	for id := range a.suspectChecked {
		if !listed[id] {
			delete(a.suspectChecked, id)
		}
	}
	a.suspectMu.Unlock()
	lost := 0
	var result error
	for _, s := range due {
		call, cancel := a.call(ctx)
		res, found, err := inspector.InspectRef(call, s.ref)
		cancel()
		if err != nil {
			result = errors.Join(result, fmt.Errorf("inspect suspect %s: %w", s.id, err))
			continue
		}
		if found {
			if phase := res.ObservedPhase(); phase == PhasePending || phase == PhaseRunning {
				continue
			}
		}
		if _, err := a.cfg.Store.settleLostAllocation(ctx, a.member, s.id); err != nil {
			result = errors.Join(result, err)
			continue
		}
		lost++
	}
	return lost, result
}
