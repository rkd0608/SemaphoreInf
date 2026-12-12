package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

type HostWorkPlan struct {
	Assignment   HostAssignment         `json:"assignment"`
	Organization string                 `json:"organization"`
	App          string                 `json:"app"`
	Revision     string                 `json:"revision"`
	SpecSHA256   string                 `json:"spec_sha256"`
	Spec         json.RawMessage        `json:"spec"`
	Image        *appspec.ResolvedImage `json:"image"`
	PrivateHost  string                 `json:"private_host"`
	Inventory    HostInventory          `json:"host_inventory"`
}

func readSharedAssignment(ctx context.Context, q queryer, id string) (HostAssignment, error) {
	var a HostAssignment
	a.Allocation = id
	err := q.QueryRow(ctx, `SELECT host_id,host_epoch,assignment_epoch,cpu_milli,memory_bytes,disk_bytes,port,gpu_uuids,state,container_name,COALESCE(app_port,0) FROM app_host_assignments WHERE allocation_id=$1 AND state IN ('pending','running')`, id).Scan(&a.Host, &a.HostEpoch, &a.Epoch, &a.Resources.CPUMilli, &a.Resources.MemoryBytes, &a.Resources.DiskBytes, &a.Port, &a.Devices, &a.State, &a.ContainerName, &a.AppPort)
	return a, err
}

// sharedParentCurrent is required on every shared allocation credential/epoch
// path. It never treats a host heartbeat as per-allocation readiness or cleanup.
func sharedParentCurrent(ctx context.Context, q queryer, id string) error {
	var ok bool
	err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app_host_assignments a JOIN app_worker_hosts h ON h.host_id=a.host_id AND h.host_epoch=a.host_epoch JOIN app_members m ON m.member_id=h.host_id AND m.epoch=h.agent_epoch WHERE a.allocation_id=$1 AND a.state IN ('pending','running') AND h.state IN ('ready','draining') AND m.kind='host' AND m.expires_at>clock_timestamp())`, id).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return ErrFenced
	}
	return nil
}

func (s *Store) HostCommands(ctx context.Context, token string) ([]HostAssignment, error) {
	m, epoch, err := s.HostForToken(ctx, token)
	if err != nil {
		return nil, err
	}
	var out []HostAssignment
	err = s.inTx(ctx, m, func(tx pgx.Tx) error {
		if _, err := lockHostForAgent(ctx, tx, m, m.ID, epoch); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT allocation_id,host_epoch,assignment_epoch,cpu_milli,memory_bytes,disk_bytes,port,gpu_uuids,state,container_name,COALESCE(app_port,0) FROM app_host_assignments WHERE host_id=$1 AND host_epoch=$2 AND state IN ('pending','running','releasing') ORDER BY assignment_epoch LIMIT 1025`, m.ID, epoch)
		if err != nil {
			return err
		}
		defer rows.Close()
		out = []HostAssignment{}
		for rows.Next() {
			a := HostAssignment{HostAssignmentRequest: HostAssignmentRequest{Host: m.ID}}
			if err := rows.Scan(&a.Allocation, &a.HostEpoch, &a.Epoch, &a.Resources.CPUMilli, &a.Resources.MemoryBytes, &a.Resources.DiskBytes, &a.Port, &a.Devices, &a.State, &a.ContainerName, &a.AppPort); err != nil {
				return err
			}
			out = append(out, a)
			if len(out) > 1024 {
				return ErrInvalid
			}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) hostPlanTx(ctx context.Context, token, id string, assignmentEpoch int64, fn func(pgx.Tx, HostWorkPlan) error) error {
	m, epoch, err := s.HostForToken(ctx, token)
	if err != nil {
		return err
	}
	return s.inTx(ctx, m, func(tx pgx.Tx) error {
		var org, app, revision string
		if err := tx.QueryRow(ctx, `SELECT COALESCE(org_id,''),app,COALESCE(org_revision_id,'') FROM app_allocations WHERE allocation_id=$1`, id).Scan(&org, &app, &revision); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrUnauthorized
			}
			return err
		}
		var hostOrg string
		if err := tx.QueryRow(ctx, `SELECT org_id FROM app_worker_hosts WHERE host_id=$1 AND host_epoch=$2`, m.ID, epoch).Scan(&hostOrg); err != nil {
			return err
		}
		if hostOrg != org {
			return ErrUnauthorized
		}
		if _, err := artifactRevision(ctx, tx, org, app, revision); err != nil {
			return err
		}
		h, err := lockHostForAgent(ctx, tx, m, m.ID, epoch)
		if err != nil {
			return err
		}
		if h.Spec.Organization != org {
			return ErrUnauthorized
		}
		a, err := lockWorkerAllocation(ctx, tx, id)
		if err != nil {
			return err
		}
		if !strings.HasPrefix(a.profile, "hostpool:") {
			return ErrUnauthorized
		}
		plan := HostWorkPlan{Organization: a.Organization, App: a.App, Revision: a.Revision, SpecSHA256: a.SpecSHA256, Spec: a.Spec, Image: a.image}
		plan.Assignment.Host = m.ID
		plan.Assignment.Allocation = id
		err = tx.QueryRow(ctx, `SELECT host_epoch,assignment_epoch,cpu_milli,memory_bytes,disk_bytes,port,gpu_uuids,state,container_name,COALESCE(app_port,0) FROM app_host_assignments WHERE allocation_id=$1 AND host_id=$2 AND host_epoch=$3 AND assignment_epoch=$4 AND state IN ('pending','running') FOR UPDATE`, id, m.ID, epoch, assignmentEpoch).Scan(&plan.Assignment.HostEpoch, &plan.Assignment.Epoch, &plan.Assignment.Resources.CPUMilli, &plan.Assignment.Resources.MemoryBytes, &plan.Assignment.Resources.DiskBytes, &plan.Assignment.Port, &plan.Assignment.Devices, &plan.Assignment.State, &plan.Assignment.ContainerName, &plan.Assignment.AppPort)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		if h.State == "draining" && plan.Assignment.State == "pending" {
			return ErrStateConflict
		}
		var report []byte
		if err := tx.QueryRow(ctx, `SELECT private_host,inventory FROM app_host_enrollment WHERE host_id=$1 AND host_epoch=$2`, m.ID, epoch).Scan(&plan.PrivateHost, &report); err != nil {
			return err
		}
		if json.Unmarshal(report, &plan.Inventory) != nil || plan.Inventory.validate(h.Spec) != nil {
			return ErrInvalid
		}
		return fn(tx, plan)
	})
}

func (s *Store) HostAssignmentPlan(ctx context.Context, token, id string, epoch int64) (HostWorkPlan, error) {
	var result HostWorkPlan
	err := s.hostPlanTx(ctx, token, id, epoch, func(_ pgx.Tx, p HostWorkPlan) error { result = p; return nil })
	return result, err
}

// DelegateHostAssignment issues only the existing per-allocation enrollment
// credential. The API derives its stable, domain-separated token from its process
// key; only a hash is persisted. Existing allocation TLS/artifact/secret gates apply.
func (s *Store) DelegateHostAssignment(ctx context.Context, hostToken, id string, epoch int64, workerToken string) (WorkerCredential, error) {
	if !validWorkerToken(workerToken, workerTokenPrefix) {
		return WorkerCredential{}, ErrInvalid
	}
	result := WorkerCredential{Token: workerToken}
	err := s.hostPlanTx(ctx, hostToken, id, epoch, func(tx pgx.Tx, p HostWorkPlan) error {
		var ref string
		if err := tx.QueryRow(ctx, `SELECT provider_ref FROM app_allocations WHERE allocation_id=$1`, id).Scan(&ref); err != nil {
			return err
		}
		var existing *string
		err := tx.QueryRow(ctx, `SELECT credential_hash FROM app_worker_enrollment WHERE allocation_id=$1 FOR UPDATE`, id).Scan(&existing)
		if err == nil && (existing == nil || *existing != hashKey(workerToken)) {
			return ErrStateConflict
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		err = tx.QueryRow(ctx, `INSERT INTO app_worker_enrollment(allocation_id,provider_ref,challenge,challenge_expires_at,public_key,credential_hash,credential_expires_at,private_host,ingress_port,ice_udp_port,route_public) VALUES($1,$2,$3,clock_timestamp(),'host-delegated',$4,clock_timestamp()+interval '20 minutes',$5,$6,0,false) ON CONFLICT(allocation_id) DO UPDATE SET credential_expires_at=clock_timestamp()+interval '20 minutes' WHERE app_worker_enrollment.provider_ref=EXCLUDED.provider_ref AND app_worker_enrollment.credential_hash=EXCLUDED.credential_hash RETURNING credential_expires_at`, id, ref, newOrgID("hd_"), hashKey(workerToken), p.PrivateHost, p.Assignment.Port).Scan(&result.ExpiresAt)
		result.RouteHost = p.PrivateHost
		return err
	})
	return result, err
}

func (s *Store) RenewHost(ctx context.Context, token string, ttl time.Duration) error {
	if ttl < time.Second || ttl > 5*time.Minute {
		return ErrInvalid
	}
	m, epoch, err := s.HostForToken(ctx, token)
	if err != nil {
		return err
	}
	return s.inTx(ctx, m, func(tx pgx.Tx) error {
		var eligible bool
		if err := tx.QueryRow(ctx, `SELECT host_epoch=$2 AND agent_epoch=$3 AND state IN ('ready','draining') FROM app_worker_hosts WHERE host_id=$1 FOR SHARE`, m.ID, epoch, m.Epoch).Scan(&eligible); err != nil {
			return err
		}
		if !eligible {
			return ErrFenced
		}
		_, err := tx.Exec(ctx, `UPDATE app_members SET expires_at=clock_timestamp()+make_interval(secs=>$3),renewed_at=clock_timestamp() WHERE member_id=$1 AND epoch=$2`, m.ID, m.Epoch, ttl.Seconds())
		return err
	})
}
