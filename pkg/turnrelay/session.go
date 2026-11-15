package turnrelay

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/logging"
	"github.com/pion/turn/v4"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// session is one relay: its own listeners, TURN server, credential and relay sockets.
type session struct {
	grant              Grant
	username, password string
	port               int
	udp                net.PacketConn
	tcp                net.Listener
	server             *turn.Server
	timer              *time.Timer

	bytesIn, bytesOut, dropped atomic.Int64
	last                       atomic.Int64

	// totals are the relay-wide running counts this session also adds to (OPS-04).
	totals        *relayTotals
	assignedAt    time.Time
	sawWorker     atomic.Bool
	revokeCounted atomic.Bool

	mu       sync.Mutex
	closed   bool
	closedTS time.Time
	conns    map[net.Conn]struct{}
	relays   map[*scopedConn]struct{}
}

func (s *session) start(cfg Config) error {
	generator := &scopedGenerator{session: s, relayIP: cfg.RelayIP}
	permit := func(_ net.Addr, peerIP net.IP) bool {
		ip, ok := netip.AddrFromSlice(peerIP)
		if ok && ip.Unmap() == s.grant.Peer.Addr() {
			return true
		}
		s.drop()
		return false
	}
	server := turn.ServerConfig{
		Realm:         realm,
		LoggerFactory: logging.NewDefaultLoggerFactory(),
		AuthHandler: func(username, realmName string, _ net.Addr) ([]byte, bool) {
			if username != s.username || realmName != realm || s.isClosed() {
				return nil, false
			}
			return turn.GenerateAuthKey(username, realm, s.password), true
		},
		PacketConnConfigs: []turn.PacketConnConfig{{PacketConn: s.udp, RelayAddressGenerator: generator, PermissionHandler: permit}},
	}
	if s.tcp != nil {
		server.ListenerConfigs = []turn.ListenerConfig{{Listener: s.tcp, RelayAddressGenerator: generator, PermissionHandler: permit}}
	}
	turnServer, err := turn.NewServer(server)
	if err != nil {
		return fmt.Errorf("turnrelay: start: %w", err)
	}
	s.server = turnServer
	return nil
}

func (s *session) ice(cfg Config) appcontrol.ICEConfiguration {
	host := net.JoinHostPort(cfg.PublicHost, strconv.Itoa(s.port))
	urls := []string{"turn:" + host + "?transport=udp"}
	if s.tcp != nil {
		urls = append(urls, "turns:"+host+"?transport=tcp")
	}
	return appcontrol.ICEConfiguration{
		ICETransportPolicy: "relay",
		ICEServers:         []appcontrol.ICEServer{{URLs: urls, Username: s.username, Credential: s.password}},
	}
}

func (s *session) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *session) closedAt() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closedTS
}

func (s *session) closeListeners() {
	if s.udp != nil {
		_ = s.udp.Close()
	}
	if s.tcp != nil {
		_ = s.tcp.Close()
	}
}

// close stops the TURN server, then closes every client connection and relay socket this
// session owns, and confirms none remains open.
func (s *session) close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed, s.closedTS = true, time.Now()
	conns := make([]net.Conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	relays := make([]*scopedConn, 0, len(s.relays))
	for r := range s.relays {
		relays = append(relays, r)
	}
	s.mu.Unlock()
	if s.timer != nil {
		s.timer.Stop()
	}
	var errs []error
	if s.server != nil {
		// Closing an already closed listener is not a failure to revoke.
		if err := s.server.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	for _, c := range conns {
		if err := c.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	for _, r := range relays {
		_ = r.Close()
	}
	s.mu.Lock()
	open := len(s.conns) + len(s.relays)
	s.mu.Unlock()
	if open != 0 {
		errs = append(errs, fmt.Errorf("turnrelay: %d connections still open", open))
	}
	if len(errs) > 0 {
		return fmt.Errorf("turnrelay: revoke %s unconfirmed: %w", s.grant.Session, errors.Join(errs...))
	}
	return nil
}

func (s *session) stats() Stats {
	s.mu.Lock()
	allocations, closed := len(s.relays), s.closed
	s.mu.Unlock()
	out := Stats{
		Session: s.grant.Session, PeerBytesIn: s.bytesIn.Load(), PeerBytesOut: s.bytesOut.Load(),
		Dropped: s.dropped.Load(), Allocations: allocations, Closed: closed, Expires: s.grant.Expires,
	}
	if last := s.last.Load(); last != 0 {
		out.LastPeerActivity = time.Unix(0, last)
	}
	return out
}

func (s *session) touch() { s.last.Store(time.Now().UnixNano()) }

// sent counts bytes relayed to the worker.
func (s *session) sent(n int) {
	s.bytesOut.Add(int64(n))
	s.totals.bytesToWorker.Add(int64(n))
	s.touch()
}

// received counts bytes relayed from the worker; the first datagram is timed from assignment.
func (s *session) received(n int) {
	s.bytesIn.Add(int64(n))
	s.totals.bytesFromWorker.Add(int64(n))
	s.touch()
	if s.sawWorker.CompareAndSwap(false, true) {
		s.totals.firstWorkerDatagram(time.Since(s.assignedAt))
	}
}

func (s *session) drop() {
	s.dropped.Add(1)
	s.totals.dropped.Add(1)
}

// track registers an owned connection unless the session is already closed.
func (s *session) trackConn(c net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.conns[c] = struct{}{}
	return true
}

func (s *session) untrackConn(c net.Conn) {
	s.mu.Lock()
	delete(s.conns, c)
	s.mu.Unlock()
}

// scopedGenerator binds each allocation's relay socket on the private relay IP and scopes it
// to the session's peer. TCP allocations (RFC 6062) are not offered.
type scopedGenerator struct {
	session *session
	relayIP netip.Addr
}

func (g *scopedGenerator) Validate() error { return nil }

func (g *scopedGenerator) AllocatePacketConn(network string, _ int) (net.PacketConn, net.Addr, error) {
	conn, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(g.relayIP, 0)))
	if err != nil {
		return nil, nil, err
	}
	scoped := &scopedConn{UDPConn: conn, session: g.session}
	s := g.session
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = conn.Close()
		return nil, nil, ErrClosed
	}
	s.relays[scoped] = struct{}{}
	s.mu.Unlock()
	return scoped, conn.LocalAddr(), nil
}

func (g *scopedGenerator) AllocateConn(string, int) (net.Conn, net.Addr, error) {
	return nil, nil, errors.New("turnrelay: TCP allocations are not offered")
}

// scopedConn exchanges datagrams only with the granted peer address. Anything else is
// dropped and counted; permitted traffic is counted as peer activity.
type scopedConn struct {
	*net.UDPConn
	session *session
	once    sync.Once
}

func (c *scopedConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	if !c.permitted(addr) {
		c.session.drop()
		return len(p), nil
	}
	n, err := c.UDPConn.WriteTo(p, addr)
	if n > 0 {
		c.session.sent(n)
	}
	return n, err
}

func (c *scopedConn) ReadFrom(p []byte) (int, net.Addr, error) {
	for {
		n, addr, err := c.UDPConn.ReadFrom(p)
		if err != nil {
			return n, addr, err
		}
		if c.permitted(addr) {
			c.session.received(n)
			return n, addr, nil
		}
		c.session.drop()
	}
}

func (c *scopedConn) permitted(addr net.Addr) bool {
	udp, ok := addr.(*net.UDPAddr)
	if !ok {
		return false
	}
	ap := udp.AddrPort()
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()) == c.session.grant.Peer
}

func (c *scopedConn) Close() error {
	err := c.UDPConn.Close()
	c.once.Do(func() {
		c.session.mu.Lock()
		delete(c.session.relays, c)
		c.session.mu.Unlock()
	})
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

// trackingListener records accepted TLS connections so revocation can close them; pion's
// server closes only the listener.
type trackingListener struct {
	net.Listener
	owner *session
}

func (l *trackingListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		tracked := &trackedConn{Conn: c, owner: l.owner}
		if l.owner.trackConn(tracked) {
			return tracked, nil
		}
		_ = c.Close()
	}
}

type trackedConn struct {
	net.Conn
	owner *session
	once  sync.Once
}

func (c *trackedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { c.owner.untrackConn(c) })
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}
