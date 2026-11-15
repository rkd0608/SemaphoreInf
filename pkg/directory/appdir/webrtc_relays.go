package appdir

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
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

// TURNRelays is WebRTCRelays backed by the platform relay's control API.
type TURNRelays struct {
	Control *turnrelay.Client
}

func (t TURNRelays) SetUp(ctx context.Context, lease appcontrol.Lease, expires time.Time) (appcontrol.ICEConfiguration, error) {
	peer, err := netip.ParseAddrPort(lease.ICEAddress)
	if err != nil {
		return appcontrol.ICEConfiguration{}, fmt.Errorf("replica has no IP ICE address: %q", lease.ICEAddress)
	}
	a, err := t.Control.Assign(ctx, turnrelay.AssignRequest{Session: lease.SessionID, Peer: peer.String(), Expires: expires})
	if err != nil {
		return appcontrol.ICEConfiguration{}, err
	}
	return a.ICE, nil
}

func (t TURNRelays) Revoke(ctx context.Context, sessionID string) error {
	return t.Control.Revoke(ctx, sessionID)
}

func (t TURNRelays) LastActivity(ctx context.Context, sessionID string) (time.Time, error) {
	stats, err := t.Control.Stats(ctx, sessionID)
	if errors.Is(err, turnrelay.ErrUnknownSession) {
		return time.Time{}, nil
	}
	return stats.LastPeerActivity, err
}

// relayExpiry is when a session's relay closes by itself: the latest moment the session can
// still run (attach window, handshake from the claim, then the maximum duration).
func relayExpiry(attachDeadline time.Time, maxDuration time.Duration) time.Time {
	return attachDeadline.Add(grantHandshakeTimeout + maxDuration)
}

// markRelayAssigned records the intent before the relay is requested, so a relay that might
// exist is always revoked once its session ends.
func (s *Store) markRelayAssigned(ctx context.Context, sessionID string) error {
	tag, err := s.pool.Exec(ctx, `
UPDATE app_webrtc_attachments SET relay_assigned_at=clock_timestamp()
WHERE session_id=$1 AND relay_assigned_at IS NULL`, sessionID)
	if err == nil && tag.RowsAffected() != 1 {
		err = errors.New("appdir: relay intent not recorded")
	}
	return err
}

func (s *Store) markRelayRevoked(ctx context.Context, sessionID string) error {
	_, err := s.pool.Exec(ctx, `
UPDATE app_webrtc_attachments SET relay_revoked_at=clock_timestamp()
WHERE session_id=$1 AND relay_revoked_at IS NULL`, sessionID)
	return err
}

// endedUnrevokedRelays lists ended sessions whose relay closure is not yet confirmed.
func (s *Store) endedUnrevokedRelays(ctx context.Context, limit int) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
SELECT wa.session_id FROM app_webrtc_attachments wa JOIN app_sessions s USING (session_id)
WHERE wa.relay_assigned_at IS NOT NULL AND wa.relay_revoked_at IS NULL AND s.state='ended'
ORDER BY s.ended_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// revokeRelay records a revocation only after the relay confirmed it.
func (g *Gateway) revokeRelay(ctx context.Context, sessionID string) error {
	if err := g.cfg.Relays.Revoke(ctx, sessionID); err != nil {
		return fmt.Errorf("relay revocation for %s unconfirmed: %w", sessionID, err)
	}
	return g.cfg.Store.markRelayRevoked(ctx, sessionID)
}

// reconcileRelays revokes the relays of every ended session, whatever ended it (release,
// abandonment, gateway or replica loss, fencing). Any gateway may run it; it is idempotent.
func (g *Gateway) reconcileRelays(ctx context.Context) error {
	if g.cfg.Relays == nil {
		return nil
	}
	ids, err := g.cfg.Store.endedUnrevokedRelays(ctx, 100)
	if err != nil {
		return err
	}
	var first error
	for _, id := range ids {
		if err := g.revokeRelay(ctx, id); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// LastActivity reports media through the session's relay, so live media keeps a quiet
// signaling connection open.
func (g *Gateway) LastActivity(ctx context.Context, lease appcontrol.Lease) (time.Time, bool) {
	s, ok := g.session(lease.SessionID)
	if !ok || !s.relayed {
		return time.Time{}, false
	}
	last, err := g.cfg.Relays.LastActivity(ctx, lease.SessionID)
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
