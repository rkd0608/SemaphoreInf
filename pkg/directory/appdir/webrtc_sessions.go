package appdir

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

// attachTerms carries a WebRTC admission's ticket into the admission transaction.
type attachTerms struct {
	ticketHash          string
	specMax, specIdle   time.Duration
	deadline            time.Time
	maxDuration, idleTO time.Duration
}

// unclaimedAttachment matches a session (alias s) that waits for its attachment within its
// window. It belongs to no gateway yet, so losing the admitting gateway does not end it.
const unclaimedAttachment = `EXISTS (SELECT 1 FROM app_webrtc_attachments wa
WHERE wa.session_id=s.session_id AND wa.claimed_at IS NULL AND wa.attach_deadline>clock_timestamp())`

// handshakeStart is when a granted session's handshake clock started: its attachment claim
// for an attached WebRTC session, otherwise its admission. Alias-free for UPDATE app_sessions.
const handshakeStart = `COALESCE((SELECT wa.claimed_at FROM app_webrtc_attachments wa
WHERE wa.session_id=app_sessions.session_id), app_sessions.admitted_at)`

func newAttachTicket() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return appcontrol.AttachTicketPrefix + hex.EncodeToString(raw[:]), nil
}

func validAttachTicket(ticket string) bool {
	body, ok := strings.CutPrefix(ticket, appcontrol.AttachTicketPrefix)
	if !ok || len(body) != 64 {
		return false
	}
	_, err := hex.DecodeString(body)
	return err == nil && strings.ToLower(body) == body
}

func wholeSeconds(d time.Duration) int {
	return max(1, int(d/time.Second))
}

// recordAttachment stores the ticket hash inside the admission transaction, after the grant
// was consumed, with the lease bounds fixed at admission.
func recordAttachment(ctx context.Context, tx pgx.Tx, sessionID string, claim *grantClaim) error {
	terms := claim.attach
	terms.maxDuration = min(terms.specMax, claim.maxDuration)
	terms.idleTO = terms.specIdle
	return tx.QueryRow(ctx, `
INSERT INTO app_webrtc_attachments (session_id,ticket_hash,attach_deadline,max_duration_s,idle_timeout_s)
VALUES ($1,$2,clock_timestamp()+make_interval(secs => $3),$4,$5)
RETURNING attach_deadline`, sessionID, terms.ticketHash, appcontrol.WebRTCAttachWindow.Seconds(),
		wholeSeconds(terms.maxDuration), int(terms.idleTO/time.Second)).Scan(&terms.deadline)
}

// claimAttachment lets one live gateway take an unclaimed, unexpired WebRTC session exactly
// once. The session moves to the claiming gateway, whose handshake clock starts now.
func (s *Store) claimAttachment(ctx context.Context, m Member, ticket, app, sessionID string, residentReady bool) (appcontrol.Lease, error) {
	if m.Kind != KindGateway || !validAttachTicket(ticket) || app == "" || len(sessionID) != 32 {
		return appcontrol.Lease{}, appcontrol.ErrSessionGrant
	}
	a := Admission{SessionID: sessionID, App: app}
	var maxSeconds, idleSeconds int
	var epoch int64
	var expires *time.Time
	var relay string
	err := s.inTx(ctx, m, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
SELECT s.tenant_id, s.replica_id, s.generation, r.endpoint, COALESCE(r.ingress_identity,''),
       COALESCE(r.ice_address,''), wa.max_duration_s, wa.idle_timeout_s,
       COALESCE(s.attachment_epoch,0), s.resident_expires_at, COALESCE(wa.relay_id,'')
FROM app_sessions s JOIN app_webrtc_attachments wa USING (session_id)
JOIN app_replicas r ON r.replica_id=s.replica_id AND r.generation=s.generation
JOIN app_members ag ON ag.member_id=r.agent_id AND ag.epoch=r.agent_epoch AND ag.expires_at>clock_timestamp()
WHERE wa.ticket_hash=$1 AND wa.session_id=$2 AND s.app=$3
  AND wa.claimed_at IS NULL AND wa.attach_deadline>clock_timestamp()
  AND (s.state='admitted' OR (s.state='connected' AND s.reattach_until>clock_timestamp()))
  AND s.end_requested_at IS NULL AND r.state IN ('ready','draining')
  AND (s.attachment_epoch IS NULL OR ($4 AND wa.relay_assigned_at IS NOT NULL AND wa.relay_revoked_at IS NULL))
FOR UPDATE OF s, wa`, hashKey(ticket), sessionID, app, residentReady).Scan(
			&a.TenantID, &a.ReplicaID, &a.Generation, &a.Endpoint, &a.IngressIdentity, &a.ICEAddress,
			&maxSeconds, &idleSeconds, &epoch, &expires, &relay)
		if errors.Is(err, pgx.ErrNoRows) {
			return appcontrol.ErrSessionGrant
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
UPDATE app_webrtc_attachments SET claimed_by=$2, claimed_epoch=$3, claimed_at=clock_timestamp()
WHERE session_id=$1`, sessionID, m.ID, m.Epoch); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE app_sessions SET gateway_id=$2, gateway_epoch=$3 WHERE session_id=$1`,
			sessionID, m.ID, m.Epoch)
		return err
	})
	if err != nil {
		return appcontrol.Lease{}, err
	}
	lease := leaseFor(a, time.Duration(idleSeconds)*time.Second, time.Duration(maxSeconds)*time.Second)
	lease.AttachmentEpoch, lease.RelayID = epoch, relay
	if expires != nil {
		lease.ResidentExpiresAt = *expires
	}
	return lease, nil
}

// sweepAbandonedAttachments settles WebRTC sessions whose window passed unclaimed, whichever
// gateway admitted them. Nothing reached the replica, so it is not recycled.
func sweepAbandonedAttachments(ctx context.Context, tx pgx.Tx) error {
	_, err := settleGatewaySessions(ctx, tx, "attach_timeout", `
s.state='admitted' AND EXISTS (SELECT 1 FROM app_webrtc_attachments wa
WHERE wa.session_id=s.session_id AND wa.claimed_at IS NULL AND wa.attach_deadline<=clock_timestamp())`)
	return err
}

// CreateWebRTCSession redeems a session grant for a WebRTC app (POST
// /v1/apps/{app}/webrtc-sessions). Admission, grant consumption and the attach ticket commit
// together; the ticket is returned only after relay setup, whose failure releases the hold.
func (g *Gateway) CreateWebRTCSession(ctx context.Context, grant, app string) (appcontrol.WebRTCSession, error) {
	if !g.cfg.SessionGrants {
		return appcontrol.WebRTCSession{}, appcontrol.ErrSessionGrant
	}
	ticket, err := newAttachTicket()
	if err != nil {
		return appcontrol.WebRTCSession{}, err
	}
	claim, err := g.grantClaim(ctx, grant, app)
	if err != nil {
		return appcontrol.WebRTCSession{}, err
	}
	claim.attach = &attachTerms{ticketHash: hashKey(ticket)}
	lease, member, err := g.acquireMember(ctx, claim.tenant, app, claim)
	if err != nil {
		return appcontrol.WebRTCSession{}, err
	}
	session := appcontrol.WebRTCSession{
		SessionID: lease.SessionID, AttachTicket: ticket, AttachExpiresAt: claim.attach.deadline,
		MaxDuration: claim.attach.maxDuration, ICE: appcontrol.ICEConfiguration{ICEServers: []appcontrol.ICEServer{}},
		ResumeGrant: lease.ResumeGrant,
	}
	if g.cfg.Relays != nil {
		ice, err := g.setUpRelay(ctx, lease, relayExpiry(session.AttachExpiresAt, session.MaxDuration))
		if err != nil {
			g.releaseUnattached(member, lease, err)
			return appcontrol.WebRTCSession{}, &appcontrol.AdmittedRefusal{
				SessionID: lease.SessionID,
				Err:       fmt.Errorf("%w: %v", appcontrol.ErrRelayUnavailable, err),
			}
		}
		if ice.ICEServers == nil {
			ice.ICEServers = []appcontrol.ICEServer{}
		}
		session.ICE = ice
	}
	return session, nil
}

// setUpRelay records the intent, then requests the relay. A failed request is revoked at
// once, in case the relay was created before the error; the reconciler retries otherwise.
func (g *Gateway) setUpRelay(ctx context.Context, lease appcontrol.Lease, expires time.Time) (appcontrol.ICEConfiguration, error) {
	if err := g.cfg.Store.markRelayAssigned(ctx, lease); err != nil {
		return appcontrol.ICEConfiguration{}, err
	}
	ice, err := g.cfg.Relays.SetUp(ctx, lease, expires)
	if err != nil {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if rerr := g.revokeRelay(cleanup, lease); rerr != nil {
			g.cfg.Logger.Warn("relay revocation after failed setup deferred to reconciliation", "error", rerr)
		}
		return appcontrol.ICEConfiguration{}, err
	}
	return ice, nil
}

func (g *Gateway) releaseUnattached(member Member, lease appcontrol.Lease, cause error) {
	cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := g.cfg.Store.releaseAttachment(cleanup, member, lease.SessionID, lease.AttachmentEpoch, "relay_setup_failed", false); err != nil {
		g.cfg.Logger.Error("webrtc session release unconfirmed after relay failure",
			"session", lease.SessionID, "relay_error", cause, "error", err)
	}
}

// ResumeWebRTC claims a detached logical session and prepares a new signaling ticket and relay.
func (g *Gateway) ResumeWebRTC(ctx context.Context, app, id, token string) (appcontrol.WebRTCSession, error) {
	if !g.cfg.SessionGrants || g.cfg.Ingress == nil || g.cfg.Relays == nil ||
		!appcontrol.ValidSessionID(id) || !appcontrol.ValidResumeGrant(token) {
		return appcontrol.WebRTCSession{}, appcontrol.ErrSessionGrant
	}
	ticket, err := newAttachTicket()
	if err != nil {
		return appcontrol.WebRTCSession{}, err
	}
	lease, member, attachDeadline, err := g.claimResident(ctx, app, id, token, ticket)
	if err != nil {
		return appcontrol.WebRTCSession{}, err
	}
	setup, cancel := context.WithDeadline(ctx, attachDeadline)
	defer cancel()
	ice, err := g.setUpRelay(setup, lease, lease.ResidentExpiresAt)
	if err != nil {
		g.releaseUnattached(member, lease, err)
		return appcontrol.WebRTCSession{}, appcontrol.ErrResidentStateLost
	}
	return appcontrol.WebRTCSession{
		SessionID: id, AttachTicket: ticket, AttachExpiresAt: attachDeadline,
		MaxDuration: lease.MaxDuration, ICE: ice, ResumeGrant: lease.ResumeGrant,
	}, nil
}

// AttachWebRTC claims an admitted WebRTC session for this gateway with its one-use ticket.
// The returned lease is then relayed like any granted WebSocket session.
func (g *Gateway) AttachWebRTC(ctx context.Context, ticket, app, sessionID string) (appcontrol.Lease, error) {
	if !g.cfg.SessionGrants {
		return appcontrol.Lease{}, appcontrol.ErrSessionGrant
	}
	member, ok := g.current()
	if !ok {
		return appcontrol.Lease{}, fmt.Errorf("app authority unavailable: %w", ErrFenced)
	}
	lease, err := g.cfg.Store.claimAttachment(ctx, member, ticket, app, sessionID, g.cfg.Ingress != nil && g.cfg.Relays != nil)
	if errors.Is(err, appcontrol.ErrSessionGrant) {
		return appcontrol.Lease{}, err
	}
	if err != nil {
		return appcontrol.Lease{}, fmt.Errorf("app authority unavailable: %w", err)
	}
	g.mu.Lock()
	g.sessions[lease.SessionID] = &gatewaySession{member: member, granted: true, relayed: g.cfg.Relays != nil, attachmentEpoch: lease.AttachmentEpoch}
	g.mu.Unlock()
	return lease, nil
}

func leaseFor(a Admission, idle, maxDuration time.Duration) appcontrol.Lease {
	lease := appcontrol.Lease{
		SessionID: a.SessionID, TenantID: a.TenantID, App: a.App,
		ReplicaID: fmt.Sprintf("%s:%d", a.ReplicaID, a.Generation), Endpoint: a.Endpoint,
		IdleTimeout: idle, MaxDuration: maxDuration, ICEAddress: a.ICEAddress,
	}
	if a.IngressIdentity != "" {
		lease.Ingress = &appcontrol.IngressTarget{Identity: a.IngressIdentity, Replica: a.ReplicaID, Generation: a.Generation}
	}
	return lease
}

// checkTransport keeps each session endpoint to its own protocol: a WebRTC app must attach
// through the WebRTC flow to receive its ICE configuration.
func checkTransport(spec appspec.Spec, claim *grantClaim) error {
	if claim == nil {
		return nil
	}
	if (spec.Protocol == "webrtc") != (claim.attach != nil) {
		return appcontrol.ErrWrongTransport
	}
	if claim.attach != nil {
		claim.attach.specMax = time.Duration(spec.Session.MaxDurationS) * time.Second
		claim.attach.specIdle = time.Duration(spec.Session.IdleTimeoutS) * time.Second
	}
	return nil
}
