package appdir

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"slices"
)

// lockHostForAgent checks both independent authority leases. A host rejoin or
// controller restart cannot make old assignment commands valid again.
func lockHostForAgent(ctx context.Context, tx pgx.Tx, agent Member, id string, epoch int64) (WorkerHost, error) {
	if agent.ID != id {
		return WorkerHost{}, ErrFenced
	}
	if err := hostActor(ctx, tx, agent, KindHost); err != nil {
		return WorkerHost{}, err
	}
	var controller Member
	controller.Kind = KindController
	if err := tx.QueryRow(ctx, `SELECT controller_id,controller_epoch FROM app_worker_hosts WHERE host_id=$1`, id).Scan(&controller.ID, &controller.Epoch); err != nil {
		return WorkerHost{}, err
	}
	if err := live(ctx, tx, controller); err != nil {
		if errors.Is(err, ErrFenced) {
			return WorkerHost{}, ErrUnavailable
		}
		return WorkerHost{}, err
	}
	if err := hostActor(ctx, tx, controller, KindController); err != nil {
		return WorkerHost{}, err
	}
	h, err := lockWorkerHost(ctx, tx, controller, id)
	if err != nil {
		return h, err
	}
	if h.Epoch != epoch || h.AgentEpoch != agent.Epoch {
		return h, ErrFenced
	}
	return h, nil
}

// RecordHostAssignmentStarted confirms a fenced start; an unconfirmed start stays
// pending and continues to reserve its devices and budgets.
func (s *Store) RecordHostAssignmentStarted(ctx context.Context, agent Member, a HostAssignment) error {
	return s.inTx(ctx, agent, func(tx pgx.Tx) error {
		h, err := lockHostForAgent(ctx, tx, agent, a.Host, a.HostEpoch)
		if err != nil {
			return err
		}
		if h.State != "ready" {
			return ErrStateConflict
		}
		var eligible bool
		if err := tx.QueryRow(ctx, `SELECT state IN ('intent','unknown','running') FROM app_allocations WHERE allocation_id=$1 FOR UPDATE`, a.Allocation).Scan(&eligible); err != nil {
			return err
		}
		if !eligible {
			return ErrStateConflict
		}
		tag, err := tx.Exec(ctx, `UPDATE app_host_assignments SET state='running',updated_at=now() WHERE allocation_id=$1 AND host_id=$2 AND host_epoch=$3 AND assignment_epoch=$4 AND state IN ('pending','running') AND request_sha256=$5 AND gpu_uuids=$6 AND container_name=$7`, a.Allocation, a.Host, a.HostEpoch, a.Epoch, hostDigest(a.HostAssignmentRequest), a.Devices, a.ContainerName)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrFenced
		}
		return nil
	})
}

// RequestHostAssignmentRelease retires empty replicas under their admission locks.
// It never returns resources. Only the authenticated host's confirmed cleanup can.
func (s *Store) RequestHostAssignmentRelease(ctx context.Context, c Member, a HostAssignment) error {
	return s.inTx(ctx, c, func(tx pgx.Tx) error {
		if err := hostActor(ctx, tx, c, KindController); err != nil {
			return err
		}
		h, err := lockWorkerHost(ctx, tx, c, a.Host)
		if err != nil {
			return err
		}
		if h.Epoch != a.HostEpoch {
			return ErrFenced
		}
		var eligible bool
		if err := tx.QueryRow(ctx, `SELECT controller_id=$2 AND controller_epoch=$3 AND state IN ('intent','unknown','running','terminating') FROM app_allocations WHERE allocation_id=$1 FOR UPDATE`, a.Allocation, c.ID, c.Epoch).Scan(&eligible); err != nil {
			return err
		}
		if !eligible {
			return ErrFenced
		}
		rows, err := tx.Query(ctx, `SELECT held FROM app_replicas WHERE agent_id=$1 ORDER BY replica_id FOR UPDATE`, a.Allocation)
		if err != nil {
			return err
		}
		for rows.Next() {
			var held int
			if err := rows.Scan(&held); err != nil {
				rows.Close()
				return err
			}
			if held != 0 {
				rows.Close()
				return ErrStateConflict
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE app_replicas SET state='retiring' WHERE agent_id=$1 AND state IN ('starting','ready','draining','recycling')`, a.Allocation); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE app_host_assignments SET state='releasing',updated_at=now() WHERE allocation_id=$1 AND host_id=$2 AND host_epoch=$3 AND assignment_epoch=$4 AND state IN ('pending','running','releasing')`, a.Allocation, a.Host, a.HostEpoch, a.Epoch)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrFenced
		}
		_, err = tx.Exec(ctx, `UPDATE app_allocations SET state='terminating',updated_at=now() WHERE allocation_id=$1`, a.Allocation)
		return err
	})
}

// HostCleanupResult is reported by the trusted host runtime only after its actual
// stop/process/device checks. There is no public endpoint accepting these booleans.
// Runtime wiring must supply this result; metadata tests cannot qualify GPU cleanup.
type HostCleanupResult struct {
	ContainerGone, AncillaryGone, NoGPUProcesses, GPUBaseline bool
	ContainerName                                             string
	Devices                                                   []string
	// FaultedDevices were excused from the idle baseline because they faulted (Plan 38 M4).
	// Each must be one of Devices and quarantined; the rest of the set met the baseline.
	FaultedDevices []string `json:"faulted_devices,omitempty"`
}

func (s *Store) ConfirmHostAssignmentReleased(ctx context.Context, agent Member, a HostAssignment, clean HostCleanupResult) error {
	if !clean.ContainerGone || !clean.AncillaryGone || !clean.NoGPUProcesses || !clean.GPUBaseline {
		return ErrStateConflict
	}
	return s.inTx(ctx, agent, func(tx pgx.Tx) error {
		_, err := lockHostForAgent(ctx, tx, agent, a.Host, a.HostEpoch)
		if err != nil {
			return err
		}
		var state, name string
		var devices []string
		err = tx.QueryRow(ctx, `SELECT state,gpu_uuids,container_name FROM app_host_assignments WHERE allocation_id=$1 AND host_id=$2 AND host_epoch=$3 AND assignment_epoch=$4 FOR UPDATE`, a.Allocation, a.Host, a.HostEpoch, a.Epoch).Scan(&state, &devices, &name)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrFenced
		}
		if err != nil {
			return err
		}
		if state == "released" {
			if clean.ContainerName != name || !slices.Equal(clean.Devices, devices) {
				return ErrStateConflict
			}
			return nil
		}
		if state != "releasing" {
			return ErrStateConflict
		}
		observed := slices.Clone(clean.Devices)
		expected := slices.Clone(devices)
		slices.Sort(observed)
		slices.Sort(expected)
		if clean.ContainerName != name || !slices.Equal(observed, expected) {
			return ErrStateConflict
		}
		if err := excusedFaultedDevices(ctx, tx, a.Host, devices, clean.FaultedDevices); err != nil {
			return err
		}
		var terminating bool
		if err := tx.QueryRow(ctx, `SELECT state='terminating' FROM app_allocations WHERE allocation_id=$1 FOR UPDATE`, a.Allocation).Scan(&terminating); err != nil {
			return err
		}
		if !terminating {
			return ErrStateConflict
		}
		// Admission is already retired. Lock the replica rows again before the
		// independent host cleanup proof can settle their inner stop records.
		rows, err := tx.Query(ctx, `SELECT held FROM app_replicas WHERE agent_id=$1 ORDER BY replica_id FOR UPDATE`, a.Allocation)
		if err != nil {
			return err
		}
		for rows.Next() {
			var held int
			if err := rows.Scan(&held); err != nil {
				rows.Close()
				return err
			}
			if held != 0 {
				rows.Close()
				return ErrStateConflict
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE app_replicas SET state='removed',stop_confirmed=true,updated_at=now() WHERE agent_id=$1`, a.Allocation); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE app_host_devices SET allocation_id=NULL WHERE host_id=$1 AND allocation_id=$2`, a.Host, a.Allocation)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != int64(len(devices)) {
			return ErrStateConflict
		}
		ports, err := tx.Exec(ctx, `DELETE FROM app_host_ports WHERE allocation_id=$1 AND host_id=$2`, a.Allocation, a.Host)
		if err != nil {
			return err
		}
		if ports.RowsAffected() != 2 {
			return ErrStateConflict
		}
		_, err = tx.Exec(ctx, `UPDATE app_host_assignments SET state='released',updated_at=now() WHERE allocation_id=$1`, a.Allocation)
		return err
	})
}
