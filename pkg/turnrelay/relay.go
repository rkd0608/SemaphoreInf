// Package turnrelay is the platform's scoped browser media relay (CORE-03d). It runs outside
// the worker. Each admitted WebRTC session gets its own TURN listener port (UDP, and TURN over
// TLS when a certificate is configured), its own credential, and relay sockets that exchange
// datagrams with exactly one peer: the admitted worker's ICE address. Revocation closes all of
// it and is confirmed before it returns; every relay also closes itself at its grant's expiry.
package turnrelay

import (
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

const (
	realm = "semaphore"
	// maxGrant includes the longest session and the initial attach and handshake windows.
	maxGrant = 24*time.Hour + time.Minute
	// closedRetention keeps a revoked session's final stats readable for confirmation.
	closedRetention = 10 * time.Minute
)

var (
	ErrInvalidGrant = errors.New("turnrelay: invalid grant")
	ErrExists       = errors.New("turnrelay: session already has a relay")
	ErrNoPorts      = errors.New("turnrelay: no listener port available")
	ErrClosed       = errors.New("turnrelay: relay closed")
)

// Config fixes where the relay listens and relays. PublicHost is the name clients use in ICE
// URLs (it must match the TLS certificate for TURN over TLS). ListenIP faces clients; RelayIP
// is the private address relay sockets bind to, the only one workers see.
type Config struct {
	PublicHost       string
	ListenIP         netip.Addr
	RelayIP          netip.Addr
	PortMin, PortMax int
	TLS              *tls.Config
	Logger           *slog.Logger
}

// Grant scopes one relay to one session and one worker ICE address until Expires.
type Grant struct {
	Session string
	Peer    netip.AddrPort
	Expires time.Time
}

// Assignment is what the client receives: relay-only ICE configuration for this session.
type Assignment struct {
	Session string
	ICE     appcontrol.ICEConfiguration
	Expires time.Time
}

// Stats reports a relay's peer traffic. LastPeerActivity is the last datagram exchanged with
// the worker, so live media can keep a quiet signaling connection alive.
type Stats struct {
	Session          string    `json:"session_id"`
	PeerBytesIn      int64     `json:"peer_bytes_in"`
	PeerBytesOut     int64     `json:"peer_bytes_out"`
	Dropped          int64     `json:"dropped"`
	LastPeerActivity time.Time `json:"last_peer_activity"`
	Allocations      int       `json:"allocations"`
	Closed           bool      `json:"closed"`
	Expires          time.Time `json:"expires_at"`
}

type Relay struct {
	cfg      Config
	totals   *relayTotals
	mu       sync.Mutex
	closed   bool
	sessions map[string]*session
	ports    map[int]string
	revoked  map[string]time.Time
}

func New(cfg Config) (*Relay, error) {
	switch {
	case cfg.PublicHost == "" || strings.ContainsAny(cfg.PublicHost, "/?#@ "):
		return nil, errors.New("turnrelay: public host required")
	case !cfg.ListenIP.IsValid() || !cfg.RelayIP.IsValid() || !cfg.RelayIP.Is4():
		return nil, errors.New("turnrelay: listen IP and an IPv4 relay IP required")
	case cfg.PortMin < 1 || cfg.PortMax > 65535 || cfg.PortMin > cfg.PortMax:
		return nil, errors.New("turnrelay: invalid listener port range")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	return &Relay{
		cfg: cfg, totals: &relayTotals{}, sessions: map[string]*session{}, ports: map[int]string{},
		revoked: map[string]time.Time{},
	}, nil
}

func validSession(id string) bool {
	_, err := hex.DecodeString(id)
	return len(id) == 32 && err == nil && strings.ToLower(id) == id
}

func validGrant(g Grant, now time.Time) error {
	peer := g.Peer.Addr().Unmap()
	switch {
	case !validSession(g.Session):
		return fmt.Errorf("%w: session", ErrInvalidGrant)
	case !g.Peer.IsValid() || g.Peer.Port() == 0 || !peer.Is4() || peer.IsUnspecified() || peer.IsMulticast():
		return fmt.Errorf("%w: peer must be a unicast IPv4 address and port", ErrInvalidGrant)
	case !g.Expires.After(now) || g.Expires.After(now.Add(maxGrant)):
		return fmt.Errorf("%w: expiry", ErrInvalidGrant)
	}
	return nil
}

// Assign starts the session's relay on a free listener port and returns its ICE configuration.
func (r *Relay) Assign(g Grant) (Assignment, error) {
	now := time.Now()
	if err := validGrant(g, now); err != nil {
		r.totals.invalidGrant.Add(1)
		return Assignment{}, err
	}
	g.Peer = netip.AddrPortFrom(g.Peer.Addr().Unmap(), g.Peer.Port())
	password, err := randomHex(32)
	if err != nil {
		return Assignment{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		r.totals.closed.Add(1)
		return Assignment{}, ErrClosed
	}
	now = time.Now()
	if err := validGrant(g, now); err != nil {
		r.totals.invalidGrant.Add(1)
		return Assignment{}, err
	}
	r.pruneLocked(now)
	if _, ok := r.sessions[g.Session]; ok || r.revoked[g.Session].After(now) {
		r.totals.exists.Add(1)
		return Assignment{}, ErrExists
	}
	s := &session{
		grant: g, username: g.Session, password: password, totals: r.totals, assignedAt: now,
		conns: map[net.Conn]struct{}{}, relays: map[*scopedConn]struct{}{},
	}
	if err := r.listenLocked(s); err != nil {
		r.totals.noPorts.Add(1)
		return Assignment{}, err
	}
	if err := s.start(r.cfg); err != nil {
		s.closeListeners()
		r.totals.startFailed.Add(1)
		return Assignment{}, err
	}
	r.totals.assigned.Add(1)
	r.sessions[g.Session], r.ports[s.port] = s, g.Session
	s.timer = time.AfterFunc(time.Until(g.Expires), func() {
		if err := r.Revoke(g.Session); err != nil {
			r.cfg.Logger.Error("relay expiry unconfirmed", "session", g.Session, "error", err)
		}
	})
	r.cfg.Logger.Info("relay assigned", "session", g.Session, "port", s.port, "peer", g.Peer.String())
	return Assignment{Session: g.Session, ICE: s.ice(r.cfg), Expires: g.Expires}, nil
}

// listenLocked binds the first port in range free for both UDP and TCP.
func (r *Relay) listenLocked(s *session) error {
	for port := r.cfg.PortMin; port <= r.cfg.PortMax; port++ {
		if _, used := r.ports[port]; used {
			continue
		}
		address := net.JoinHostPort(r.cfg.ListenIP.String(), strconv.Itoa(port))
		udp, err := net.ListenPacket("udp", address)
		if err != nil {
			continue
		}
		var listener net.Listener
		if r.cfg.TLS != nil {
			tcp, err := net.Listen("tcp", address)
			if err != nil {
				_ = udp.Close()
				continue
			}
			listener = &trackingListener{Listener: tls.NewListener(tcp, r.cfg.TLS), owner: s}
		}
		s.port, s.udp, s.tcp = port, udp, listener
		return nil
	}
	return ErrNoPorts
}

func (r *Relay) pruneLocked(now time.Time) {
	for id, s := range r.sessions {
		if s.isClosed() && now.Sub(s.closedAt()) > closedRetention {
			delete(r.sessions, id)
		}
	}
	for id, deadline := range r.revoked {
		if !deadline.After(now) {
			delete(r.revoked, id)
		}
	}
}

// Revoke closes the session's relay and confirms that its listeners, relay sockets and client
// connections are closed. Revoking an unknown or already closed session succeeds.
func (r *Relay) Revoke(id string) error {
	r.mu.Lock()
	s, ok := r.sessions[id]
	// A gateway may revoke a potentially assigned relay before a delayed Assign
	// request arrives. Fence that ID for the maximum lifetime of such a grant.
	if !ok && validSession(id) {
		now := time.Now()
		r.pruneLocked(now)
		if _, exists := r.revoked[id]; !exists {
			r.revoked[id] = now.Add(maxGrant)
		}
	} else if ok {
		r.revoked[id] = s.grant.Expires
	}
	r.mu.Unlock()
	if !ok {
		return nil
	}
	if err := s.close(); err != nil {
		return err
	}
	if s.revokeCounted.CompareAndSwap(false, true) {
		r.totals.revoked.Add(1)
	}
	r.mu.Lock()
	if r.ports[s.port] == id {
		delete(r.ports, s.port)
	}
	r.mu.Unlock()
	r.cfg.Logger.Info("relay revoked", "session", id)
	return nil
}

// Stats reports a session's relay, including one recently revoked.
func (r *Relay) Stats(id string) (Stats, bool) {
	r.mu.Lock()
	s, ok := r.sessions[id]
	r.mu.Unlock()
	if !ok {
		return Stats{}, false
	}
	return s.stats(), true
}

// Close revokes every relay; it returns the first unconfirmed revocation.
func (r *Relay) Close() error {
	r.mu.Lock()
	r.closed = true
	ids := make([]string, 0, len(r.sessions))
	for id := range r.sessions {
		ids = append(ids, id)
	}
	r.mu.Unlock()
	var first error
	for _, id := range ids {
		if err := r.Revoke(id); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func randomHex(n int) (string, error) {
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}
