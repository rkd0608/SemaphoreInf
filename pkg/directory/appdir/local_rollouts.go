package appdir

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

// LocalRolloutDirectory gives an operator-selected CPU agent two fixed slots for one
// organization app. Generic and provider-allocated agents do not claim these apps.
type LocalRolloutDirectory struct {
	*Store
	App string
}

// ParseOrgSpec admits organization revisions. They run on dedicated prepared workers, which
// support GPUs and any warm floor the spec allows. WebRTC revisions must declare their ICE UDP
// port (appspec.ValidateHosted); their signaling is the app's WebSocket on its path. HTTP
// streaming revisions are served by the streaming request route (CORE-03f).
func ParseOrgSpec(app string, raw []byte) (appspec.Spec, error) {
	spec, err := appspec.Parse(raw)
	if err != nil || spec.Name != app ||
		(spec.Protocol != "websocket" && spec.Protocol != "webrtc" && spec.Protocol != "http_stream") {
		return appspec.Spec{}, errors.New("appdir: organization apps require a valid WebSocket, WebRTC or HTTP-streaming spec with a matching name")
	}
	if err := spec.ValidateHosted(); err != nil {
		return appspec.Spec{}, fmt.Errorf("appdir: %w", err)
	}
	return spec, nil
}

// ParseLocalOrgSpec admits the organization revisions a local rollout agent can run: its two
// fixed CPU slots hold no GPU and at most one warm replica besides a candidate.
func ParseLocalOrgSpec(app string, raw []byte) (appspec.Spec, error) {
	spec, err := ParseOrgSpec(app, raw)
	if err != nil {
		return appspec.Spec{}, err
	}
	if spec.GPU.Count != 0 || spec.Scaling.MinWarm > 1 {
		return appspec.Spec{}, errors.New("appdir: local rollouts require a CPU app with min_warm at most one")
	}
	return spec, nil
}

func (d LocalRolloutDirectory) ClaimSlot(ctx context.Context, m Member, claim SlotClaim) (AppRecord, Replica, bool, error) {
	if m.Kind != KindAgent || claim.Slot.GPUCount != 0 || claim.Slot.GPUType != "" || claim.Slot.SpecSHA256 != "" ||
		claim.ReplicaID == "" || claim.Host == "" || claim.Port < 1 || claim.Port > 65535 {
		return AppRecord{}, Replica{}, false, errors.New("appdir: invalid local rollout slot")
	}
	var rec AppRecord
	var replica Replica
	err := d.inTx(ctx, m, func(tx pgx.Tx) error {
		var org string
		err := tx.QueryRow(ctx, `
SELECT tenant_id FROM app_registry WHERE app=$1 AND state='active' AND left(tenant_id,4)='org_'
FOR UPDATE`, d.App).Scan(&org)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := settleFailedCandidate(ctx, tx, org, d.App); err != nil {
			return err
		}
		var revision string
		err = tx.QueryRow(ctx, `
SELECT v.revision_id,v.spec,v.spec_sha256,g.version,g.updated_at,v.resolved_image,cardinality(v.secret_versions)>0
FROM app_org_revision_state s
JOIN app_registry g ON g.app=s.app AND g.tenant_id=s.org_id
JOIN app_org_revisions v ON v.org_id=s.org_id AND v.app=s.app
 AND v.revision_id IN (s.active_revision_id,s.desired_revision_id)
WHERE s.org_id=$1 AND s.app=$2
  AND s.admission_mode<>'suspended'
  AND NOT EXISTS (
    SELECT 1 FROM app_replicas r WHERE r.app=s.app AND r.org_revision_id=v.revision_id
    AND r.state IN ('starting','ready','draining','recycling','failed','retiring')
  )
  AND (SELECT count(*) FROM app_replicas r WHERE r.app=s.app
       AND r.state IN ('starting','ready','draining','recycling','failed','retiring')) < 2
ORDER BY (v.revision_id=s.active_revision_id) DESC
LIMIT 1`, org, d.App).Scan(&revision, &rec.Spec, &rec.SpecSHA256, &rec.Version, &rec.UpdatedAt, &rec.ResolvedImage, &rec.RuntimeSecrets)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		spec, err := ParseLocalOrgSpec(d.App, rec.Spec)
		if err != nil {
			return err
		}
		if spec.Artifacts != nil && rec.ResolvedImage == nil {
			return ErrOrgImageProof
		}
		if rec.ResolvedImage != nil {
			if digest, err := spec.Digest(); err != nil || digest != rec.SpecSHA256 || rec.ResolvedImage.ValidateFor(spec.Image) != nil {
				return ErrOrgImageProof
			}
		}
		rec.App, rec.TenantID, rec.State = d.App, org, "active"
		endpoint := url.URL{Scheme: "http", Host: net.JoinHostPort(claim.Host, strconv.Itoa(claim.Port)), Path: spec.Path}
		replica = Replica{
			ID: claim.ReplicaID, App: d.App, SpecSHA256: rec.SpecSHA256,
			Endpoint: endpoint.String(), Capacity: spec.Capacity(),
		}
		replica.ICEAddress = replicaICEAddress(spec, replica.Endpoint, claim.ICEPort)
		_, err = tx.Exec(ctx, `
INSERT INTO app_replicas (replica_id,app,spec_sha256,agent_id,agent_epoch,endpoint,capacity,restart_after_session,state,org_revision_id,org_start_phase,ice_address)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'starting',$9,$10,NULLIF($11,''))`,
			replica.ID, d.App, rec.SpecSHA256, m.ID, m.Epoch, replica.Endpoint, replica.Capacity, spec.RestartAfterSession(), revision, appcontrol.StartupSpec, replica.ICEAddress)
		return err
	})
	return rec, replica, err == nil && replica.ID != "", err
}

func settleFailedCandidate(ctx context.Context, tx pgx.Tx, org, app string) error {
	tag, err := tx.Exec(ctx, `
UPDATE app_org_deployment_operations o SET state='failed',updated_at=now()
FROM app_org_revision_state s
WHERE s.org_id=$1 AND s.app=$2 AND o.org_id=s.org_id AND o.app=s.app
 AND o.state='staged' AND o.revision_id=s.desired_revision_id AND s.desired_revision_id<>s.active_revision_id
 AND EXISTS (SELECT 1 FROM app_replicas r WHERE r.app=s.app AND r.org_revision_id=o.revision_id AND r.org_start_failed)`, org, app)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	_, err = tx.Exec(ctx, `
UPDATE app_org_revision_state SET desired_revision_id=active_revision_id WHERE org_id=$1 AND app=$2`, org, app)
	return err
}

func (d LocalRolloutDirectory) Replicas(ctx context.Context, m Member) ([]Replica, error) {
	rows, err := d.pool.Query(ctx, `
SELECT r.replica_id,r.app,r.spec_sha256,r.endpoint,r.state,r.capacity,r.held,r.generation,
 COALESCE(g.state='active' AND s.admission_mode<>'suspended'
   AND r.org_revision_id IN (s.active_revision_id,s.desired_revision_id),false)
FROM app_replicas r
LEFT JOIN app_registry g ON g.app=r.app
LEFT JOIN app_org_revision_state s ON s.org_id=g.tenant_id AND s.app=r.app
WHERE r.agent_id=$1 AND r.agent_epoch=$2 AND r.app=$3 ORDER BY r.replica_id`, m.ID, m.Epoch, d.App)
	return collectReplicas(rows, err)
}

// BeginRetirement makes the worker non-admittable before Close and reserves its slot until
// ConfirmStopped. Recheck the app under lock because the agent's replica list is a snapshot.
func (d LocalRolloutDirectory) BeginRetirement(ctx context.Context, m Member, id string) error {
	return d.inTx(ctx, m, func(tx pgx.Tx) error {
		var app string
		if err := tx.QueryRow(ctx, `SELECT app FROM app_registry WHERE app=$1 FOR SHARE`, d.App).Scan(&app); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
UPDATE app_replicas r SET state='retiring',updated_at=now()
FROM app_registry g JOIN app_org_revision_state s ON s.org_id=g.tenant_id AND s.app=g.app
WHERE r.replica_id=$1 AND r.agent_id=$2 AND r.agent_epoch=$3 AND r.app=$4 AND r.app=g.app
 AND r.org_revision_id IS NOT NULL AND r.held=0 AND r.state IN ('starting','ready','draining','recycling')
 AND (g.state<>'active' OR s.admission_mode='suspended' OR r.org_revision_id NOT IN (s.active_revision_id,s.desired_revision_id))`,
			id, m.ID, m.Epoch, app)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrStateConflict
		}
		return err
	})
}

// ConfirmStopped records only workers the current owner has successfully closed. During
// agent shutdown, settle any sessions on those workers before recording their removal.
func (d LocalRolloutDirectory) ConfirmStopped(ctx context.Context, m Member, ids []string) error {
	return d.inTx(ctx, m, func(tx pgx.Tx) error {
		if _, _, err := settleAgentReplicas(ctx, tx, `r.agent_id=$1 AND r.agent_epoch=$2 AND r.app=$3
 AND r.org_revision_id IS NOT NULL AND r.replica_id=ANY($4)`, m.ID, m.Epoch, d.App, ids); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
UPDATE app_replicas SET state='removed',updated_at=now()
WHERE agent_id=$1 AND agent_epoch=$2 AND app=$3 AND org_revision_id IS NOT NULL AND replica_id=ANY($4) AND state='lost'`,
			m.ID, m.Epoch, d.App, ids)
		return err
	})
}

// ConfirmReaped reconciles prior epochs after the host has confirmed its labelled workers are gone.
func (d LocalRolloutDirectory) ConfirmReaped(ctx context.Context, m Member) error {
	return d.inTx(ctx, m, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE app_replicas SET state='removed',updated_at=now()
WHERE agent_id=$1 AND agent_epoch<$2 AND app=$3 AND org_revision_id IS NOT NULL AND state='lost'`, m.ID, m.Epoch, d.App)
		return err
	})
}

func (d LocalRolloutDirectory) Transition(ctx context.Context, m Member, id, from, to string) error {
	switch {
	case from == StateStarting && to == StateFailed:
		return d.RecordStartupFailure(ctx, m, id, StartupFailureWrite{Reason: "phase_failed"})
	case from == StateRecycling && to == StateFailed:
		// An unreported recycle failure still keeps a reason and the step reached (ADR-067).
		return d.RecordRecycleFailure(ctx, m, id, RecycleFailureWrite{Reason: "recycle_failed"})
	}
	return d.Store.Transition(ctx, m, id, from, to)
}
