package appdir

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/turnrelay"
)

// WebRTCRelays manages each WebRTC session's scoped media relay (CORE-03d). SetUp returns the
// session's ICE configuration; the relay must forward only to lease.ICEAddress and close by
// itself at expires. Revoke must return nil only once closure is confirmed. LastActivity
// reports the last media exchanged with the worker, zero if none.
type WebRTCRelays interface {
	SetUp(ctx context.Context, lease appcontrol.Lease, expires time.Time) (appcontrol.ICEConfiguration, error)
	Revoke(ctx context.Context, sessionID string) error
	LastActivity(ctx context.Context, sessionID string) (time.Time, error)
}

// RelayControl is one relay's control API (turnrelay.Client).
type RelayControl interface {
	Assign(context.Context, turnrelay.AssignRequest) (turnrelay.AssignResponse, error)
	Revoke(context.Context, string) error
	Stats(context.Context, string) (turnrelay.Stats, error)
}

// TURNRelays is WebRTCRelays backed by the platform relays' control APIs. With more than one
// relay (one per zone, hardening 2026-12-17) every session is assigned on each and the client
// gets every relay's ICE servers, so it can fall back to another zone; a session needs only
// one relay to answer.
type TURNRelays struct {
	Relays []RelayControl
}

func (t TURNRelays) SetUp(ctx context.Context, lease appcontrol.Lease, expires time.Time) (appcontrol.ICEConfiguration, error) {
	peer, err := netip.ParseAddrPort(lease.ICEAddress)
	if err != nil {
		return appcontrol.ICEConfiguration{}, fmt.Errorf("replica has no IP ICE address: %q", lease.ICEAddress)
	}
	if len(t.Relays) == 0 {
		return appcontrol.ICEConfiguration{}, errors.New("no TURN relay configured")
	}
	req := turnrelay.AssignRequest{Session: relayID(lease), Peer: peer.String(), Expires: expires}
	results := make([]turnrelay.AssignResponse, len(t.Relays))
	errs := make([]error, len(t.Relays))
	var wg sync.WaitGroup
	for i, relay := range t.Relays {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = relay.Assign(ctx, req)
		}()
	}
	wg.Wait()
	var out appcontrol.ICEConfiguration
	for i, relay := range t.Relays {
		if errs[i] != nil {
			// It may have half-made the assignment: close it; it expires by itself anyway.
			_ = relay.Revoke(context.WithoutCancel(ctx), req.Session)
			continue
		}
		out.ICEServers = append(out.ICEServers, results[i].ICE.ICEServers...)
		if out.ICETransportPolicy == "" {
			out.ICETransportPolicy = results[i].ICE.ICETransportPolicy
		}
	}
	if len(out.ICEServers) == 0 {
		return appcontrol.ICEConfiguration{}, errors.Join(errs...)
	}
	return out, nil
}

// Revoke returns nil only when every relay confirmed closure.
func (t TURNRelays) Revoke(ctx context.Context, sessionID string) error {
	var errs []error
	for _, relay := range t.Relays {
		errs = append(errs, relay.Revoke(ctx, sessionID))
	}
	return errors.Join(errs...)
}

// LastActivity is the latest media any relay saw for the session.
func (t TURNRelays) LastActivity(ctx context.Context, sessionID string) (time.Time, error) {
	var latest time.Time
	var errs []error
	for _, relay := range t.Relays {
		stats, err := relay.Stats(ctx, sessionID)
		switch {
		case errors.Is(err, turnrelay.ErrUnknownSession):
		case err != nil:
			errs = append(errs, err)
		case stats.LastPeerActivity.After(latest):
			latest = stats.LastPeerActivity
		}
	}
	if latest.IsZero() {
		return time.Time{}, errors.Join(errs...)
	}
	return latest, nil
}

// relayExpiry is when a session's relay closes by itself: the latest moment the session can
// still run (attach window, handshake from the claim, then the maximum duration).
func relayExpiry(attachDeadline time.Time, maxDuration time.Duration) time.Time {
	return attachDeadline.Add(grantHandshakeTimeout + maxDuration)
}

func relayID(lease appcontrol.Lease) string {
	if lease.RelayID != "" {
		return lease.RelayID
	}
	return lease.SessionID
}

// markRelayAssigned records the intent before the relay is requested, so a relay that might
// exist is always revoked once its session ends.
func (s *Store) markRelayAssigned(ctx context.Context, lease appcontrol.Lease) error {
	tag, err := s.pool.Exec(ctx, `
WITH live AS (
  SELECT session_id FROM app_sessions
  WHERE session_id=$1 AND state<>'ended' AND end_requested_at IS NULL FOR UPDATE
)
UPDATE app_webrtc_attachments wa SET relay_assigned_at=clock_timestamp()
FROM live WHERE live.session_id=wa.session_id
  AND COALESCE(wa.relay_id,wa.session_id)=$2 AND wa.relay_assigned_at IS NULL
  AND wa.attach_deadline>clock_timestamp()`, lease.SessionID, relayID(lease))
	if err == nil && tag.RowsAffected() != 1 {
		err = errors.New("appdir: relay intent not recorded")
	}
	return err
}

func (s *Store) markRelayRevoked(ctx context.Context, lease appcontrol.Lease) error {
	_, err := s.pool.Exec(ctx, `
UPDATE app_webrtc_attachments SET relay_revoked_at=clock_timestamp()
WHERE session_id=$1 AND COALESCE(relay_id,session_id)=$2 AND relay_revoked_at IS NULL`, lease.SessionID, relayID(lease))
	return err
}

// endedUnrevokedRelays lists ended sessions whose relay closure is not yet confirmed.
func (s *Store) endedUnrevokedRelays(ctx context.Context, limit int) ([]appcontrol.Lease, error) {
	rows, err := s.pool.Query(ctx, `
SELECT wa.session_id, COALESCE(wa.relay_id,wa.session_id)
FROM app_webrtc_attachments wa JOIN app_sessions s USING (session_id)
WHERE wa.relay_assigned_at IS NOT NULL AND wa.relay_revoked_at IS NULL AND s.state='ended'
ORDER BY s.ended_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (appcontrol.Lease, error) {
		var lease appcontrol.Lease
		err := row.Scan(&lease.SessionID, &lease.RelayID)
		return lease, err
	})
}

// revokeRelay records a revocation only after the relay confirmed it.
func (g *Gateway) revokeRelay(ctx context.Context, lease appcontrol.Lease) error {
	if err := g.cfg.Relays.Revoke(ctx, relayID(lease)); err != nil {
		return fmt.Errorf("relay revocation for %s unconfirmed: %w", lease.SessionID, err)
	}
	return g.cfg.Store.markRelayRevoked(ctx, lease)
}

// reconcileRelays revokes the relays of every ended session, whatever ended it (release,
// abandonment, gateway or replica loss, fencing). Any gateway may run it; it is idempotent.
func (g *Gateway) reconcileRelays(ctx context.Context) error {
	if g.cfg.Relays == nil {
		return nil
	}
	leases, err := g.cfg.Store.endedUnrevokedRelays(ctx, 100)
	if err != nil {
		return err
	}
	var first error
	for _, lease := range leases {
		if err := g.revokeRelay(ctx, lease); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// LastActivity reports media through the session's relay, so live media keeps a quiet
// signaling connection open.
func (g *Gateway) LastActivity(ctx context.Context, lease appcontrol.Lease) (time.Time, bool) {
	s, ok := g.session(lease.SessionID)
	if !ok || !s.relayed || s.attachmentEpoch != lease.AttachmentEpoch {
		return time.Time{}, false
	}
	last, err := g.cfg.Relays.LastActivity(ctx, relayID(lease))
	if err != nil {
		g.cfg.Logger.Warn("relay activity unavailable", "session", lease.SessionID, "error", err)
		return time.Time{}, false
	}
	return last, !last.IsZero()
}

// replicaICEAddress puts a WebRTC replica's ICE port on the host the platform dials for that
// replica (for allocated workers, the provider-assigned address), never on a host the worker
// reports separately, so a relay can only ever reach the admitted worker.
func replicaICEAddress(spec appspec.Spec, endpoint string, icePort int) string {
	if spec.WebRTC == nil || icePort < 1 || icePort > 65535 {
		return ""
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	return net.JoinHostPort(u.Hostname(), strconv.Itoa(icePort))
}
