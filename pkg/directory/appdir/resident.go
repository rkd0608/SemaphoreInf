package appdir

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/ingress"
)

const (
	residentGrace          = 30 * time.Second
	residentControlTimeout = 2 * time.Second
)

func (g *Gateway) checkResident(spec appspec.Spec, claim *grantClaim) error {
	if spec.Session.ResidentReconnect && (claim == nil || g.cfg.Ingress == nil ||
		(spec.Protocol == "webrtc" && g.cfg.Relays == nil)) {
		return appcontrol.ErrUnsupportedProtocol
	}
	if claim != nil {
		claim.resident = spec.Session.ResidentReconnect
		if claim.resident && claim.resumeGrant == "" {
			claim.resumeGrant = newOrgID(appcontrol.ResumeGrantPrefix)
		}
	}
	return nil
}

// StartResident binds the attachment to the runtime before the upstream socket opens.
func (g *Gateway) StartResident(ctx context.Context, lease appcontrol.Lease) error {
	action := appcontrol.ResidentStart
	if lease.AttachmentEpoch > 1 {
		action = appcontrol.ResidentResume
	}
	return g.residentCommand(ctx, lease, action)
}

func (g *Gateway) residentCommand(ctx context.Context, lease appcontrol.Lease, action string) error {
	if lease.AttachmentEpoch < 1 || lease.Ingress == nil || g.cfg.Ingress == nil {
		return ErrFenced
	}
	target, err := url.Parse(lease.Endpoint)
	if err != nil || target.Scheme != "https" || target.Host == "" || target.User != nil {
		return ErrFenced
	}
	target = &url.URL{Scheme: "https", Host: target.Host, Path: appcontrol.ResidentControlPath}
	command := appcontrol.ResidentCommand{Action: action, SessionID: lease.SessionID, AttachmentEpoch: lease.AttachmentEpoch}
	if action == appcontrol.ResidentDetach && lease.PlaybackAccounting {
		if lease.PlaybackBoundary == nil || lease.PlaybackBoundary.PlayedThrough > lease.PlaybackBoundary.AcceptedThrough {
			return errors.New("resident playback boundary unavailable")
		}
		command.Playback = lease.PlaybackBoundary
	}
	body, err := json.Marshal(command)
	if err != nil {
		return err
	}
	call, cancel := context.WithTimeout(ctx, residentControlTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(call, http.MethodPost, target.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(ingress.ReplicaHeader, lease.Ingress.Replica)
	request.Header.Set(ingress.GenerationHeader, strconv.FormatInt(lease.Ingress.Generation, 10))
	transport := &http.Transport{TLSClientConfig: g.cfg.Ingress.TLSConfig(lease.Ingress.Identity)}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return errors.New("resident lifecycle call failed")
	}
	defer func() { _ = response.Body.Close() }()
	var receipt appcontrol.ResidentReceipt
	data, err := io.ReadAll(io.LimitReader(response.Body, 1025))
	if err != nil || len(data) > 1024 || response.StatusCode != http.StatusOK ||
		json.Unmarshal(data, &receipt) != nil {
		return errors.New("resident lifecycle receipt did not match")
	}
	if boundary := command.Playback; boundary != nil {
		if receipt.Playback == nil || *receipt.Playback != *boundary || receipt.GeneratedThrough == nil ||
			*receipt.GeneratedThrough < boundary.AcceptedThrough {
			return errors.New("resident playback receipt did not match")
		}
		receipt.Playback = boundary
	}
	if receipt.ResidentCommand != command {
		return errors.New("resident lifecycle receipt did not match")
	}
	return nil
}

// detachResident reports whether the directory committed detach. An error means the
// runtime acknowledged but the directory result may be uncertain, so the caller must
// not end an attachment that the next gateway could already be claiming.
func (g *Gateway) detachResident(ctx context.Context, lease appcontrol.Lease, member Member) (bool, error) {
	if err := g.residentCommand(ctx, lease, appcontrol.ResidentDetach); err != nil {
		g.cfg.Logger.Warn("resident detach unconfirmed", "session", lease.SessionID)
		return false, nil
	}
	err := g.cfg.Store.inTx(ctx, member, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE app_sessions s
SET detached_until=LEAST(s.resident_expires_at,statement_timestamp()+make_interval(secs => $5))
WHERE s.session_id=$1 AND s.gateway_id=$2 AND s.gateway_epoch=$3 AND s.attachment_epoch=$4
  AND s.state='connected' AND s.detached_until IS NULL AND s.reattach_until IS NULL AND s.end_requested_at IS NULL
  AND s.resident_expires_at>statement_timestamp()
  AND NOT EXISTS (SELECT 1 FROM app_webrtc_attachments wa WHERE wa.session_id=s.session_id
    AND (wa.relay_assigned_at IS NULL OR wa.relay_revoked_at IS NULL))
  AND EXISTS (
    SELECT 1 FROM app_replicas r JOIN app_members a ON a.member_id=r.agent_id AND a.epoch=r.agent_epoch
    WHERE r.replica_id=s.replica_id AND r.generation=s.generation AND r.state IN ('ready','draining')
      AND a.expires_at>clock_timestamp()
  )`, lease.SessionID, member.ID, member.Epoch, lease.AttachmentEpoch, residentGrace.Seconds())
		if err == nil && tag.RowsAffected() != 1 {
			return ErrFenced
		}
		return err
	})
	if err != nil && !errors.Is(err, ErrFenced) {
		g.cfg.Logger.Warn("resident detach could not be recorded", "session", lease.SessionID, "error", err)
	}
	return err == nil, err
}

type detachedTarget struct {
	ID, Replica, Identity, Endpoint string
	Generation, Epoch               int64
}

func (g *Gateway) finishDetached(ctx context.Context) error {
	store := g.cfg.Store
	rows, err := store.pool.Query(ctx, `
SELECT s.session_id,s.replica_id,COALESCE(r.ingress_identity,''),r.endpoint,s.generation,s.attachment_epoch
FROM app_sessions s JOIN app_replicas r ON r.replica_id=s.replica_id
WHERE s.state='connected' AND s.detached_until IS NOT NULL
  AND (s.detached_until<=clock_timestamp() OR s.end_requested_at IS NOT NULL)
ORDER BY LEAST(s.detached_until,s.end_requested_at) LIMIT 32`)
	if err != nil {
		return err
	}
	targets, err := pgx.CollectRows(rows, pgx.RowToStructByPos[detachedTarget])
	if err != nil {
		return err
	}
	for _, target := range targets {
		lease := appcontrol.Lease{
			SessionID: target.ID, Endpoint: target.Endpoint, AttachmentEpoch: target.Epoch,
			Ingress: &appcontrol.IngressTarget{Identity: target.Identity, Replica: target.Replica, Generation: target.Generation},
		}
		reason := appcontrol.ResidentGraceExpired
		if err := g.residentCommand(ctx, lease, appcontrol.ResidentEnd); err != nil {
			reason = appcontrol.ResidentEndFailed
			g.cfg.Logger.Warn("detached runtime end unconfirmed; recycle required", "session", target.ID)
		}
		if err := store.settleDetached(ctx, target, reason); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) settleDetached(ctx context.Context, target detachedTarget, reason string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = settleGatewaySessions(ctx, tx, reason, `
s.session_id=$2 AND s.state='connected' AND s.attachment_epoch=$3
AND s.detached_until IS NOT NULL
AND (s.detached_until<=clock_timestamp() OR s.end_requested_at IS NOT NULL)`, target.ID, target.Epoch)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ResumeResident claims the next attachment on the original replica. The old grant is
// consumed and its replacement is stored in the same directory transaction.
func (g *Gateway) ResumeResident(ctx context.Context, app, id, token string) (appcontrol.Lease, error) {
	if !g.cfg.SessionGrants || g.cfg.Ingress == nil || !appcontrol.ValidSessionID(id) || !appcontrol.ValidResumeGrant(token) {
		return appcontrol.Lease{}, appcontrol.ErrSessionGrant
	}
	lease, member, _, err := g.claimResident(ctx, app, id, token, "")
	if err != nil {
		return appcontrol.Lease{}, err
	}
	g.mu.Lock()
	g.sessions[id] = &gatewaySession{member: member, granted: true, attachmentEpoch: lease.AttachmentEpoch}
	g.mu.Unlock()
	return lease, nil
}

func (g *Gateway) claimResident(ctx context.Context, app, id, token, ticket string) (appcontrol.Lease, Member, time.Time, error) {
	m, ok := g.current()
	if !ok {
		return appcontrol.Lease{}, Member{}, time.Time{}, ErrFenced
	}
	webrtc := ticket != ""
	var relay string
	if webrtc {
		relay = newOrgID("")[:32]
	}
	admission := Admission{SessionID: id, App: app}
	nextGrant := newOrgID(appcontrol.ResumeGrantPrefix)
	var epoch int64
	var expires, until *time.Time
	var attachDeadline time.Time
	var idle int
	var terminal, available, expired, playbackAccounting bool
	err := g.cfg.Store.inTx(ctx, m, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
SELECT s.tenant_id,s.replica_id,s.generation,r.endpoint,COALESCE(r.ingress_identity,''),
       COALESCE(r.ice_address,''),
       s.attachment_epoch,s.resident_expires_at,s.detached_until,
       (v.spec->'session'->>'idle_timeout_s')::int,
       COALESCE((v.spec->'session'->>'playback_accounting')::bool,false),
       s.state='ended' OR s.end_requested_at IS NOT NULL,
       COALESCE(r.state IN ('ready','draining') AND r.generation=s.generation
           AND r.gateway_path_generation=r.generation AND r.ingress_identity IS NOT NULL
           AND EXISTS (SELECT 1 FROM app_members a WHERE a.member_id=r.agent_id AND a.epoch=r.agent_epoch
                AND a.expires_at>clock_timestamp()),false),
       COALESCE(s.detached_until<=clock_timestamp(),false)
FROM app_sessions s JOIN app_replicas r ON r.replica_id=s.replica_id
JOIN app_org_revisions v ON v.revision_id=s.org_revision_id AND v.org_id=s.tenant_id AND v.app=s.app
WHERE s.session_id=$1 AND s.app=$2 AND s.resume_hash=$3
  AND (v.spec->>'protocol'='webrtc')=$4 FOR UPDATE OF s`, id, app, hashKey(token), webrtc).
			Scan(&admission.TenantID, &admission.ReplicaID, &admission.Generation, &admission.Endpoint,
				&admission.IngressIdentity, &admission.ICEAddress, &epoch, &expires, &until, &idle, &playbackAccounting, &terminal, &available, &expired)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return appcontrol.ErrSessionGrant
		case err != nil:
			return err
		case terminal || !available || expired:
			return appcontrol.ErrResidentStateLost
		case until == nil:
			return appcontrol.ErrResidentNotDetached
		case expires == nil:
			return appcontrol.ErrResidentStateLost
		}
		err = tx.QueryRow(ctx, `
UPDATE app_sessions SET attachment_epoch=attachment_epoch+1,gateway_id=$2,gateway_epoch=$3,
  resume_hash=$4,reattach_until=LEAST(detached_until,clock_timestamp()+make_interval(secs => $5)),
  detached_until=NULL
WHERE session_id=$1 AND detached_until>clock_timestamp()
RETURNING reattach_until`, id, m.ID, m.Epoch, hashKey(nextGrant), grantHandshakeTimeout.Seconds()).Scan(&attachDeadline)
		if errors.Is(err, pgx.ErrNoRows) {
			return appcontrol.ErrResidentStateLost
		}
		if err == nil && webrtc {
			// A new ticket and relay ID are installed atomically with the new epoch.
			// The old assignment must already be confirmed closed.
			tag, updateErr := tx.Exec(ctx, `
UPDATE app_webrtc_attachments SET ticket_hash=$2,attach_deadline=$3,relay_id=$4,
  claimed_by=NULL,claimed_epoch=NULL,claimed_at=NULL,relay_assigned_at=NULL,relay_revoked_at=NULL
WHERE session_id=$1 AND relay_revoked_at IS NOT NULL`, id, hashKey(ticket), attachDeadline, relay)
			if updateErr == nil && tag.RowsAffected() != 1 {
				return appcontrol.ErrResidentStateLost
			}
			return updateErr
		}
		return err
	})
	if err != nil {
		switch {
		case errors.Is(err, appcontrol.ErrSessionGrant), errors.Is(err, appcontrol.ErrResidentStateLost), errors.Is(err, appcontrol.ErrResidentNotDetached):
			return appcontrol.Lease{}, Member{}, time.Time{}, err
		default:
			return appcontrol.Lease{}, Member{}, time.Time{}, errors.New("resident session authority unavailable")
		}
	}
	lease := leaseFor(admission, time.Duration(idle)*time.Second, time.Until(*expires))
	lease.AttachmentEpoch, lease.ResumeGrant, lease.ResidentExpiresAt = epoch+1, nextGrant, *expires
	lease.RelayID = relay
	lease.PlaybackAccounting = playbackAccounting
	return lease, m, attachDeadline, nil
}

func (s *Store) confirmReattach(ctx context.Context, member Member, lease appcontrol.Lease) error {
	return s.inTx(ctx, member, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE app_sessions SET reattach_until=NULL WHERE session_id=$1 AND gateway_id=$2 AND gateway_epoch=$3
  AND attachment_epoch=$4 AND state='connected' AND end_requested_at IS NULL
  AND reattach_until>clock_timestamp()`, lease.SessionID, member.ID, member.Epoch, lease.AttachmentEpoch)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrFenced
		}
		return err
	})
}
