package appdir

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/ingress"
)

const (
	workerTokenPrefix = "aw_"
	agentTokenPrefix  = "ae_"
	workerTokenLength = 67
)

// PreparedWorker is one joined incarnation of a prepared allocation's trusted agent. The agent
// credential is valid only for this epoch, while its lease is live and the allocation runs.
type PreparedWorker struct {
	Member         Member          `json:"member"`
	AgentToken     string          `json:"agent_token"`
	HostAssignment *HostAssignment `json:"host_assignment,omitempty"`
}

func validWorkerToken(token, prefix string) bool {
	return len(token) == workerTokenLength && token[:len(prefix)] == prefix
}

// JoinPreparedWorker starts a new agent epoch for the enrolled allocation. The join rotates
// the epoch credential and clears artifact verification, so the new incarnation must verify
// its own bundle before it can claim or ready a replica.
func (s *Store) JoinPreparedWorker(ctx context.Context, id, workerToken, address string, ttl time.Duration) (PreparedWorker, error) {
	if !validWorkerToken(workerToken, workerTokenPrefix) {
		return PreparedWorker{}, ErrUnauthorized
	}
	if address == "" || ttl < time.Second || ttl > 5*time.Minute {
		return PreparedWorker{}, errors.New("appdir: prepared worker join needs an address and a lease between 1s and 5m")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return PreparedWorker{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	a, err := lockWorkerAllocation(ctx, tx, id)
	if err != nil {
		return PreparedWorker{}, err
	}
	var ref string
	var route WorkerRoute
	err = tx.QueryRow(ctx, `
SELECT provider_ref,private_host,ingress_port,ice_udp_port,route_public FROM app_worker_enrollment
WHERE allocation_id=$1 AND credential_hash=$2 AND credential_expires_at>clock_timestamp() FOR UPDATE`,
		id, hashKey(workerToken)).Scan(&ref, &route.Host, &route.IngressPort, &route.ICEUDPPort, &route.Public)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && ref != a.ref) {
		return PreparedWorker{}, ErrUnauthorized
	}
	if err != nil {
		return PreparedWorker{}, err
	}
	if err := checkWorkerRoute(a.profile, route); err != nil {
		return PreparedWorker{}, err
	}
	if route.Host != "" && address != route.Host {
		return PreparedWorker{}, ErrUnauthorized
	}
	m, err := joinTx(ctx, tx, KindAgent, id, address, ttl)
	if err != nil {
		return PreparedWorker{}, err
	}
	worker := PreparedWorker{Member: m, AgentToken: newOrgID(agentTokenPrefix)}
	if strings.HasPrefix(a.profile, "hostpool:") {
		assigned, err := readSharedAssignment(ctx, tx, id)
		if err != nil {
			return PreparedWorker{}, err
		}
		worker.HostAssignment = &assigned
	}
	if _, err := tx.Exec(ctx, `
UPDATE app_worker_enrollment SET agent_epoch=$2,agent_token_hash=$3,artifact_verified_at=NULL,artifact_verified_epoch=NULL
WHERE allocation_id=$1`, id, m.Epoch, hashKey(worker.AgentToken)); err != nil {
		return PreparedWorker{}, err
	}
	return worker, tx.Commit(ctx)
}

// PreparedWorkerForToken resolves an epoch credential to the one incarnation it names while
// that epoch is current and the allocation runs. Lease liveness is checked per operation, so a
// lapsed lease is fenced and a late Leave stays a no-op, as for other agents.
func (s *Store) PreparedWorkerForToken(ctx context.Context, token string) (Member, error) {
	if !validWorkerToken(token, agentTokenPrefix) {
		return Member{}, ErrUnauthorized
	}
	m := Member{Kind: KindAgent}
	var profile string
	err := s.pool.QueryRow(ctx, `
SELECT e.allocation_id,e.agent_epoch,a.profile_id FROM app_worker_enrollment e
JOIN app_allocations a ON a.allocation_id=e.allocation_id AND a.provider_ref=e.provider_ref
JOIN app_members m ON m.member_id=e.allocation_id AND m.epoch=e.agent_epoch
WHERE e.agent_token_hash=$1 AND a.state='running' AND NOT a.orphan AND a.org_revision_id IS NOT NULL
  AND m.kind='agent'`, hashKey(token)).Scan(&m.ID, &m.Epoch, &profile)
	if errors.Is(err, pgx.ErrNoRows) {
		return Member{}, ErrUnauthorized
	}
	if err == nil && strings.HasPrefix(profile, "hostpool:") {
		err = sharedParentCurrent(ctx, s.pool, m.ID)
	}
	return m, err
}

// PreparedWorkerEpochLive reports whether allocation's agent epoch is current and the
// allocation runs, under the same conditions as PreparedWorkerForToken but without the epoch
// credential. A gateway checks it before it accepts a worker link for that epoch (ADR-120).
// It returns ErrUnauthorized for any other epoch or a stopped allocation.
func (s *Store) PreparedWorkerEpochLive(ctx context.Context, allocation string, epoch int64) error {
	var live bool
	var profile string
	err := s.pool.QueryRow(ctx, `
SELECT true,a.profile_id FROM app_worker_enrollment e
JOIN app_allocations a ON a.allocation_id=e.allocation_id AND a.provider_ref=e.provider_ref
JOIN app_members m ON m.member_id=e.allocation_id AND m.epoch=e.agent_epoch
WHERE e.allocation_id=$1 AND e.agent_epoch=$2 AND a.state='running' AND NOT a.orphan
  AND a.org_revision_id IS NOT NULL AND m.kind='agent'`, allocation, epoch).Scan(&live, &profile)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrUnauthorized
	}
	if err == nil && strings.HasPrefix(profile, "hostpool:") {
		err = sharedParentCurrent(ctx, s.pool, allocation)
	}
	return err
}

// PreparedWorkerDirectory is the agent directory of one prepared allocation. The member ID is
// the allocation ID. It runs exactly one replica of the allocation's prepared revision.
// WorkerToken is needed only for Join; the control plane's agent API leaves it empty.
type PreparedWorkerDirectory struct {
	*Store
	WorkerToken string
}

func (d PreparedWorkerDirectory) Join(ctx context.Context, kind, id, address string, ttl time.Duration) (Member, error) {
	if kind != KindAgent {
		return Member{}, errors.New("appdir: prepared workers join as agents")
	}
	w, err := d.JoinPreparedWorker(ctx, id, d.WorkerToken, address, ttl)
	return w.Member, err
}

// ClaimSlot reports no claim until this epoch has verified the exact bundle (enrolling).
// The replica row carries the allocation's revision and spec for the readiness check.
func (d PreparedWorkerDirectory) ClaimSlot(ctx context.Context, m Member, claim SlotClaim) (AppRecord, Replica, bool, error) {
	if m.Kind != KindAgent || claim.ReplicaID == "" || claim.Host == "" ||
		claim.Port < 0 || claim.Port > 65535 {
		return AppRecord{}, Replica{}, false, errors.New("appdir: invalid prepared worker slot")
	}
	var rec AppRecord
	var replica Replica
	err := d.allocationTx(ctx, m, func(tx pgx.Tx, a workerAllocation) error {
		if claim.Slot.SpecSHA256 != "" && claim.Slot.SpecSHA256 != a.SpecSHA256 {
			return ErrStateConflict
		}
		var verified bool
		var route WorkerRoute
		err := tx.QueryRow(ctx, `
SELECT agent_epoch=$2 AND artifact_verified_epoch=$2 AND artifact_verified_at IS NOT NULL,
 private_host,ingress_port,ice_udp_port,route_public
FROM app_worker_enrollment WHERE allocation_id=$1 AND provider_ref=$3 FOR SHARE`, m.ID, m.Epoch, a.ref).
			Scan(&verified, &route.Host, &route.IngressPort, &route.ICEUDPPort, &route.Public)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !verified) {
			return nil
		}
		if err != nil {
			return err
		}
		var open bool
		if err := tx.QueryRow(ctx, `
SELECT EXISTS(SELECT 1 FROM app_replicas WHERE agent_id=$1 AND agent_epoch=$2
 AND state IN ('starting','ready','draining','recycling','failed','retiring'))`, m.ID, m.Epoch).Scan(&open); err != nil || open {
			return err
		}
		// A revision whose start-up failed the same way too often starts nothing more
		// (ADR-144); the controller releases this worker.
		if failed, err := checkStartGuard(ctx, tx, a.Revision, d.startGuardPolicy()); err != nil || failed != nil {
			return err
		}
		spec, err := appspec.Parse(a.Spec)
		if err != nil {
			return err
		}
		// The revision must match the worker's attested accelerator exactly (R7): a GPU slot
		// serves only its own GPU type and count, and a CPU slot still serves only CPU.
		if !spec.AllowsGPU(appspec.GPU{Type: claim.Slot.GPUType, Count: claim.Slot.GPUCount}) {
			return errors.New("appdir: the revision does not match this worker slot's accelerator")
		}
		if err := checkWorkerRoute(a.profile, route); err != nil {
			return err
		}
		var endpoint string
		icePort := claim.ICEPort
		if route.Host != "" {
			endpoint, err = route.endpointForClaim(claim, spec)
			icePort = route.ICEUDPPort
		} else {
			endpoint, err = preparedEndpoint(ctx, tx, m.ID, claim, spec)
		}
		if err != nil {
			return err
		}
		// The gateway reaches this replica only over mutual TLS bound to this epoch.
		if !urlSafeID(m.ID) {
			return errors.New("appdir: prepared allocation ID is not a valid ingress identity")
		}
		identity := ingress.WorkerIdentity(m.ID, m.Epoch)
		// The worker must load the pinned versions through its epoch credential before start.
		image, err := placementImage(ctx, tx, m.ID, a.Revision, a.image, spec.Image)
		if err != nil {
			return err
		}
		rec = AppRecord{
			App: a.App, TenantID: a.Organization, State: "active", Spec: a.Spec, SpecSHA256: a.SpecSHA256,
			ResolvedImage: image, RuntimeSecrets: len(a.secretVersions) > 0,
		}
		replica = Replica{
			ID: claim.ReplicaID, App: a.App, SpecSHA256: a.SpecSHA256, Endpoint: endpoint, Capacity: spec.Capacity(),
			ICEAddress: replicaICEAddress(spec, endpoint, icePort),
		}
		_, err = tx.Exec(ctx, `
INSERT INTO app_replicas (replica_id,app,spec_sha256,agent_id,agent_epoch,endpoint,capacity,restart_after_session,state,org_revision_id,org_start_phase,ingress_identity,ice_address)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'starting',$9,$10,$11,NULLIF($12,''))`,
			replica.ID, a.App, a.SpecSHA256, m.ID, m.Epoch, endpoint, replica.Capacity, spec.RestartAfterSession(), a.Revision, appcontrol.StartupSpec, identity, replica.ICEAddress)
		return err
	})
	return rec, replica, err == nil && replica.ID != "", err
}

// allocationTx locks the allocation before the member, the same order as join and verification.
func (d PreparedWorkerDirectory) allocationTx(ctx context.Context, m Member, fn func(pgx.Tx, workerAllocation) error) error {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	a, err := lockWorkerAllocation(ctx, tx, m.ID)
	if err != nil {
		return err
	}
	if err := live(ctx, tx, m); err != nil {
		return err
	}
	if err := fn(tx, a); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// urlSafeID keeps the ingress identity URI equal to its unescaped SQL form.
func urlSafeID(id string) bool {
	for _, c := range id {
		safe := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_'
		if !safe {
			return false
		}
	}
	return id != ""
}

func (r WorkerRoute) endpointForClaim(claim SlotClaim, spec appspec.Spec) (string, error) {
	if claim.Host != r.Host || claim.Port != r.IngressPort ||
		(spec.WebRTC != nil && (r.ICEUDPPort == 0 || claim.ICEPort != r.ICEUDPPort)) {
		return "", ErrUnauthorized
	}
	base := url.URL{Scheme: "https", Host: net.JoinHostPort(r.Host, strconv.Itoa(r.IngressPort)), Path: spec.Path}
	return base.String(), nil
}

// preparedEndpoint is the compatibility path for workers without a named launch profile.
// Prefer the provider's allocation receipt when present and require HTTPS for mutual TLS.
func preparedEndpoint(ctx context.Context, tx pgx.Tx, id string, claim SlotClaim, spec appspec.Spec) (string, error) {
	var assigned string
	if err := tx.QueryRow(ctx, `SELECT COALESCE(endpoint,'') FROM app_allocations WHERE allocation_id=$1`, id).Scan(&assigned); err != nil {
		return "", err
	}
	if assigned != "" {
		base, err := url.Parse(assigned)
		if err != nil || base.Scheme != "https" || base.Host == "" {
			return "", errors.New("appdir: prepared workers need an https provider-assigned endpoint")
		}
		base.Path = spec.Path
		return base.String(), nil
	}
	port := claim.Port
	if port == 0 {
		port = spec.Port
	}
	u := url.URL{Scheme: "https", Host: net.JoinHostPort(claim.Host, strconv.Itoa(port)), Path: spec.Path}
	return u.String(), nil
}

// Replicas marks a replica current while its allocation runs a revision the app still serves.
func (d PreparedWorkerDirectory) Replicas(ctx context.Context, m Member) ([]Replica, error) {
	rows, err := d.pool.Query(ctx, `
SELECT r.replica_id,r.app,r.spec_sha256,r.endpoint,r.state,r.capacity,r.held,r.generation,
 COALESCE(a.state='running' AND NOT a.orphan AND a.release_requested_at IS NULL
   AND g.state='active' AND s.admission_mode<>'suspended'
   AND r.org_revision_id=a.org_revision_id AND r.org_revision_id IN (s.active_revision_id,s.desired_revision_id),false)
FROM app_replicas r
JOIN app_allocations a ON a.allocation_id=r.agent_id
LEFT JOIN app_registry g ON g.app=r.app AND g.tenant_id=a.org_id
LEFT JOIN app_org_revision_state s ON s.org_id=a.org_id AND s.app=r.app
WHERE r.agent_id=$1 AND r.agent_epoch=$2 ORDER BY r.replica_id`, m.ID, m.Epoch)
	return collectReplicas(rows, err)
}

// PreparedWorkers returns the directory the control plane's agent API uses for epoch credentials.
func (s *Store) PreparedWorkers() PreparedWorkerDirectory { return PreparedWorkerDirectory{Store: s} }

// RenewIngress issues a certificate only while the allocation and member are locked
// current. It never rejoins, extends the lease or modifies replica/artifact authority.
func (d PreparedWorkerDirectory) RenewIngress(ctx context.Context, m Member, authority *ingress.Authority, csr []byte, lifetime time.Duration) ([]byte, error) {
	if m.Kind != KindAgent || authority == nil {
		return nil, ErrUnauthorized
	}
	var certificate []byte
	err := d.allocationTx(ctx, m, func(tx pgx.Tx, _ workerAllocation) error {
		var err error
		certificate, err = authority.IssueWorker(csr, ingress.WorkerIdentity(m.ID, m.Epoch), lifetime)
		return err
	})
	if err != nil {
		return nil, err
	}
	return certificate, nil
}
