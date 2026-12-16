package appdir

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
)

// Returning a quarantined GPU to service (Plan 38 M7). An operator asks; the GPU moves to
// 'clearing' and is still never reserved. The host agent confirms in the same loop that reports
// faults: it reports first, then drops its own record of each clearing GPU that is not faulting
// now, then confirms. A fault reported before the confirmation quarantines the GPU again, so a
// GPU is never healthy in the record while its agent still excuses it from cleanup. Every step
// is written to app_host_device_events.

// HostDeviceEvent is one audited step in a GPU's health.
type HostDeviceEvent struct {
	Event     string    `json:"event"`
	Reason    string    `json:"reason,omitempty"`
	Actor     string    `json:"actor"`
	RequestID string    `json:"request_id,omitempty"`
	At        time.Time `json:"at"`
}

// HostDeviceHealth is one GPU that is not in service, with its audit trail, newest last.
type HostDeviceHealth struct {
	Host       string            `json:"host"`
	UUID       string            `json:"uuid"`
	Health     string            `json:"health"`
	Reason     string            `json:"reason,omitempty"`
	ChangedAt  *time.Time        `json:"changed_at,omitempty"`
	Allocation string            `json:"allocation,omitempty"`
	Events     []HostDeviceEvent `json:"events"`
}

const (
	maxUnhealthyDevices    = 1000
	maxDeviceEventsShown   = 20
	maxDeviceClearReason   = 500
	deviceEventQuarantined = "quarantined"
	deviceEventClearAsked  = "clear_requested"
	deviceEventCleared     = "cleared"
)

var deviceOperator = regexp.MustCompile(`^[A-Za-z0-9._@+-]{1,64}$`)

func validClearReason(reason string) bool {
	reason = strings.TrimSpace(reason)
	if reason == "" || len(reason) > maxDeviceClearReason {
		return false
	}
	return !strings.ContainsFunc(reason, func(r rune) bool { return unicode.IsControl(r) })
}

func deviceEvent(ctx context.Context, tx pgx.Tx, host, uuid, event, reason, actor string) error {
	requestID, _ := ctx.Value(orgAuditRequestKey{}).(string)
	_, err := tx.Exec(ctx, `INSERT INTO app_host_device_events(host_id,gpu_uuid,event,reason,actor,request_id) VALUES($1,$2,$3,$4,$5,NULLIF($6,''))`, host, uuid, event, reason, actor, requestID)
	return err
}

// UnhealthyHostDevices lists every GPU that is quarantined or clearing, for operators.
func (s *Store) UnhealthyHostDevices(ctx context.Context) ([]HostDeviceHealth, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `SELECT host_id,gpu_uuid,health,health_reason,health_changed_at,COALESCE(allocation_id,'') FROM app_host_devices WHERE health<>'healthy' ORDER BY host_id,gpu_uuid LIMIT $1`, maxUnhealthyDevices+1)
	if err != nil {
		return nil, err
	}
	out := []HostDeviceHealth{}
	for rows.Next() {
		d := HostDeviceHealth{Events: []HostDeviceEvent{}}
		if err := rows.Scan(&d.Host, &d.UUID, &d.Health, &d.Reason, &d.ChangedAt, &d.Allocation); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) > maxUnhealthyDevices {
		return nil, errors.New("too many unhealthy GPUs to list")
	}
	for i := range out {
		events, err := deviceEvents(ctx, tx, out[i].Host, out[i].UUID)
		if err != nil {
			return nil, err
		}
		out[i].Events = events
	}
	return out, nil
}

func deviceEvents(ctx context.Context, tx pgx.Tx, host, uuid string) ([]HostDeviceEvent, error) {
	rows, err := tx.Query(ctx, `SELECT event,reason,actor,COALESCE(request_id,''),at FROM (SELECT * FROM app_host_device_events WHERE host_id=$1 AND gpu_uuid=$2 ORDER BY event_id DESC LIMIT $3) e ORDER BY event_id`, host, uuid, maxDeviceEventsShown)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HostDeviceEvent{}
	for rows.Next() {
		var e HostDeviceEvent
		if err := rows.Scan(&e.Event, &e.Reason, &e.Actor, &e.RequestID, &e.At); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// RequestHostDeviceClear asks the host to return a quarantined GPU to service. The GPU must hold
// no allocation and be in no open assignment, so no cleanup can still need to excuse it. Asking
// again while it is clearing changes nothing but is recorded. The operator name is self-declared
// under the shared operator credential; the request ID ties it to the API log. The host cannot
// prove the GPU is sound (a past Xid is not visible to its probe): the reason is the evidence.
func (s *Store) RequestHostDeviceClear(ctx context.Context, host, uuid, operator, reason string) (HostDeviceHealth, error) {
	out := HostDeviceHealth{Host: host, UUID: uuid}
	if !hostID.MatchString(host) || !hostGPUUUID.MatchString(uuid) || !deviceOperator.MatchString(operator) || !validClearReason(reason) {
		return out, ErrInvalid
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var allocation *string
	err = tx.QueryRow(ctx, `SELECT health,health_reason,health_changed_at,allocation_id FROM app_host_devices WHERE host_id=$1 AND gpu_uuid=$2 FOR UPDATE`, host, uuid).Scan(&out.Health, &out.Reason, &out.ChangedAt, &allocation)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, ErrNotFound
	}
	if err != nil {
		return out, err
	}
	switch out.Health {
	case "clearing": // asked again: no change, but who asked and why is still recorded
		if err := deviceEvent(ctx, tx, host, uuid, deviceEventClearAsked, strings.TrimSpace(reason), "operator:"+operator); err != nil {
			return out, err
		}
		if out.Events, err = deviceEvents(ctx, tx, host, uuid); err != nil {
			return out, err
		}
		return out, tx.Commit(ctx)
	case "quarantined":
	default:
		return out, ErrStateConflict
	}
	var open bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app_host_assignments WHERE host_id=$1 AND state<>'released' AND $2=ANY(gpu_uuids))`, host, uuid).Scan(&open); err != nil {
		return out, err
	}
	if allocation != nil || open {
		return out, ErrStateConflict
	}
	if err := tx.QueryRow(ctx, `UPDATE app_host_devices SET health='clearing',health_changed_at=now() WHERE host_id=$1 AND gpu_uuid=$2 RETURNING health,health_changed_at`, host, uuid).Scan(&out.Health, &out.ChangedAt); err != nil {
		return out, err
	}
	if err := deviceEvent(ctx, tx, host, uuid, deviceEventClearAsked, strings.TrimSpace(reason), "operator:"+operator); err != nil {
		return out, err
	}
	if out.Events, err = deviceEvents(ctx, tx, host, uuid); err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

// HostDeviceClears lists the agent's own GPUs that an operator asked to return to service.
func (s *Store) HostDeviceClears(ctx context.Context, agent Member, host string, epoch int64) ([]string, error) {
	var out []string
	err := s.inTx(ctx, agent, func(tx pgx.Tx) error {
		if _, err := lockHostForAgent(ctx, tx, agent, host, epoch); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT gpu_uuid FROM app_host_devices WHERE host_id=$1 AND health='clearing' ORDER BY gpu_uuid LIMIT $2`, host, maxHostDeviceFaults)
		if err != nil {
			return err
		}
		defer rows.Close()
		out = []string{}
		for rows.Next() {
			var uuid string
			if err := rows.Scan(&uuid); err != nil {
				return err
			}
			out = append(out, uuid)
		}
		return rows.Err()
	})
	return out, err
}

// ConfirmHostDeviceClears returns to service the clearing GPUs the agent has stopped excusing.
// A GPU that is no longer clearing (a fault quarantined it again) is left as it is; the result
// lists the GPUs returned.
func (s *Store) ConfirmHostDeviceClears(ctx context.Context, agent Member, host string, epoch int64, uuids []string) ([]string, error) {
	if len(uuids) == 0 || len(uuids) > maxHostDeviceFaults {
		return nil, ErrInvalid
	}
	seen := map[string]bool{}
	for _, uuid := range uuids {
		if !hostGPUUUID.MatchString(uuid) || seen[uuid] {
			return nil, ErrInvalid
		}
		seen[uuid] = true
	}
	var cleared []string
	err := s.inTx(ctx, agent, func(tx pgx.Tx) error {
		if _, err := lockHostForAgent(ctx, tx, agent, host, epoch); err != nil {
			return err
		}
		cleared = []string{}
		for _, uuid := range slices.Sorted(slices.Values(uuids)) {
			tag, err := tx.Exec(ctx, `UPDATE app_host_devices SET health='healthy',health_reason='',health_changed_at=now() WHERE host_id=$1 AND gpu_uuid=$2 AND health='clearing' AND allocation_id IS NULL`, host, uuid)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				continue
			}
			if err := deviceEvent(ctx, tx, host, uuid, deviceEventCleared, "", "host:"+agent.ID); err != nil {
				return err
			}
			cleared = append(cleared, uuid)
		}
		return nil
	})
	return cleared, err
}
