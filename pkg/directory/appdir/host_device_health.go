package appdir

import (
	"context"
	"errors"
	"regexp"
	"slices"

	"github.com/jackc/pgx/v5"
)

// Device health (Plan 38 M4). The trusted host agent reports a GPU that has faulted (lost from
// the bus, uncorrectable ECC, a row-remap failure, a fatal Xid, a downed NVLink). The GPU is
// quarantined on its own and is never reserved again until an operator clears it. A fault fails
// the whole replica that holds the GPU: its sessions end as gpu_fault, the replica is lost, and
// its worker is marked for release, so the scaler retires it and starts a replacement on healthy
// GPUs. The rest of the set returns only through the host's verified cleanup, which may excuse a
// quarantined GPU from the idle baseline and no other.

// HostDeviceFault is one faulted GPU, by UUID, with a short reason code such as xid_79, lost or
// ecc_uncorrected.
type HostDeviceFault struct {
	UUID   string `json:"uuid"`
	Reason string `json:"reason"`
}

// maxHostDeviceFaults bounds one report: a host carries at most 16 GPUs (agent.MaxGPUs).
const maxHostDeviceFaults = 16

var hostFaultReason = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)

func validHostDeviceFaults(faults []HostDeviceFault) bool {
	if len(faults) == 0 || len(faults) > maxHostDeviceFaults {
		return false
	}
	seen := map[string]bool{}
	for _, f := range faults {
		if !hostGPUUUID.MatchString(f.UUID) || !hostFaultReason.MatchString(f.Reason) || seen[f.UUID] {
			return false
		}
		seen[f.UUID] = true
	}
	return true
}

// ReportHostDeviceFaults quarantines faulted GPUs of the agent's own host and fails every
// replica that holds one. It is idempotent: a GPU already quarantined keeps its first reason.
func (s *Store) ReportHostDeviceFaults(ctx context.Context, agent Member, host string, epoch int64, faults []HostDeviceFault) error {
	if !validHostDeviceFaults(faults) {
		return ErrInvalid
	}
	return s.inTx(ctx, agent, func(tx pgx.Tx) error {
		if _, err := lockHostForAgent(ctx, tx, agent, host, epoch); err != nil {
			return err
		}
		affected := map[string]bool{}
		var allocations []string
		for _, f := range faults {
			var allocation *string
			err := tx.QueryRow(ctx, `SELECT allocation_id FROM app_host_devices WHERE host_id=$1 AND gpu_uuid=$2 FOR UPDATE`, host, f.UUID).Scan(&allocation)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrInvalid
			}
			if err != nil {
				return err
			}
			// A GPU an operator is returning to service is quarantined again by a new fault.
			tag, err := tx.Exec(ctx, `UPDATE app_host_devices SET health='quarantined',health_reason=$3,health_changed_at=now() WHERE host_id=$1 AND gpu_uuid=$2 AND health IN ('healthy','clearing')`, host, f.UUID, f.Reason)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 1 {
				if err := deviceEvent(ctx, tx, host, f.UUID, deviceEventQuarantined, f.Reason, "host:"+agent.ID); err != nil {
					return err
				}
			}
			if allocation != nil && !affected[*allocation] {
				affected[*allocation] = true
				allocations = append(allocations, *allocation)
			}
		}
		for _, id := range allocations {
			if err := failGPUFaultAllocation(ctx, tx, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// failGPUFaultAllocation ends the allocation's sessions as gpu_fault, loses its replicas and marks
// it for release. Replica rows are locked first, so an admission racing this transaction cannot
// appear after the session-end query.
func failGPUFaultAllocation(ctx context.Context, tx pgx.Tx, allocation string) error {
	rows, err := tx.Query(ctx, `SELECT replica_id FROM app_replicas WHERE agent_id=$1 ORDER BY replica_id FOR UPDATE`, allocation)
	if err != nil {
		return err
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if _, _, err := settleAgentReplicasAs(ctx, tx, ReleaseGPUFault, `r.agent_id=$1`, allocation); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE app_allocations SET release_requested_at=COALESCE(release_requested_at,clock_timestamp()),release_reason=CASE WHEN release_requested_at IS NULL THEN $2 ELSE release_reason END,updated_at=now() WHERE allocation_id=$1 AND state IN ('intent','unknown','running')`, allocation, ReleaseGPUFault)
	return err
}

// excusedFaultedDevices checks a cleanup proof's excused GPUs: each must belong to the
// assignment and be quarantined on this host.
func excusedFaultedDevices(ctx context.Context, tx pgx.Tx, host string, devices, excused []string) error {
	if len(excused) == 0 {
		return nil
	}
	seen := map[string]bool{}
	for _, d := range excused {
		if seen[d] || !slices.Contains(devices, d) {
			return ErrStateConflict
		}
		seen[d] = true
	}
	var quarantined int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM app_host_devices WHERE host_id=$1 AND gpu_uuid=ANY($2) AND health='quarantined'`, host, excused).Scan(&quarantined); err != nil {
		return err
	}
	if quarantined != len(excused) {
		return ErrStateConflict
	}
	return nil
}
