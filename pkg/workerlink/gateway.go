// Package workerlink carries the gateway-to-worker hop over connections the worker opens
// (ADR-120, CORE-02d). A worker with no inbound port dials every gateway with its epoch
// certificate; the gateway verifies the epoch identity, then opens one multiplexed stream per
// HTTP connection to that worker. Only the gateway opens streams. Everything above the stream
// (HTTP/1.1, WebSocket upgrades, warm-up, ingress refusals, the per-request replica check) is
// unchanged from the dialed path.
package workerlink

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/semaphoreinf/platform/pkg/ingress"
)

// Link bounds (ADR-120 decision 5).
const (
	KeepAliveInterval = 5 * time.Second
	// KeepAliveTimeout bounds a ping answer, so a silent link closes within 15 s.
	KeepAliveTimeout = 10 * time.Second
	HandshakeTimeout = 10 * time.Second
	// StreamOpenTimeout bounds a stream open the worker never acknowledges.
	StreamOpenTimeout = 10 * time.Second
	// StreamWindow is the per-stream receive window; yamux's 256 KiB default throttles
	// streaming responses on a cross-cloud path.
	StreamWindow = 16 << 20
	// MaxPendingHandshakes bounds unauthenticated connections on the public link listener;
	// connections beyond it are closed at once.
	MaxPendingHandshakes = 64
	// MaxPendingPerSource bounds one source address's share of the pending handshakes, so a
	// single host cannot shed every other worker.
	MaxPendingPerSource = 8
	// MaxLiveChecks bounds concurrent control-plane live checks; it is separate from the
	// handshake bound so a slow control plane does not shed handshakes.
	MaxLiveChecks = 64
	// DefaultMaxStreams is the per-link stream cap when the config sets none: slots plus warm
	// and probe headroom for a one- or few-slot replica.
	DefaultMaxStreams = 16
	// MaxLinksPerIdentity caps the links one epoch holds; a newer link closes the oldest. One
	// gateway expects one link per epoch, plus overlap while a redial replaces a dying one.
	MaxLinksPerIdentity = 4
	// LiveRecheck is how often a held link's epoch is checked again; a link also closes when its
	// worker certificate expires.
	LiveRecheck = 30 * time.Second
)

// ErrNoLink means the gateway holds no usable link to the worker epoch. The gateway treats it
// as a dial that never reached the app (ADR-093).
var ErrNoLink = errors.New("workerlink: no live link to the worker")

// LiveCheck reports whether a worker epoch identity may hold links now (its epoch is live in
// the control plane). It is called once per link, at accept.
type LiveCheck func(ctx context.Context, identity string) error

// GatewayConfig configures a gateway's worker-link listener.
type GatewayConfig struct {
	// Certificate is the gateway certificate (ingress CA, gateway identity, server use).
	Certificate tls.Certificate
	Roots       *x509.CertPool
	Live        LiveCheck
	// MaxStreams caps concurrent streams per link; zero means DefaultMaxStreams.
	MaxStreams int
	Logger     *slog.Logger
}

// Gateway accepts worker links and dials streams over them.
type Gateway struct {
	cfg     GatewayConfig
	tls     *tls.Config
	pending chan struct{}
	checks  chan struct{}

	sourceMu sync.Mutex
	sources  map[string]int

	mu        sync.Mutex
	links     map[string][]*link
	listeners []net.Listener
	closed    bool
}

type link struct {
	session *yamux.Session
	slots   chan struct{}
}

// NewGateway validates the gateway certificate and builds the listener's TLS configuration.
func NewGateway(cfg GatewayConfig) (*Gateway, error) {
	if cfg.Roots == nil || cfg.Live == nil || len(cfg.Certificate.Certificate) == 0 {
		return nil, errors.New("workerlink: gateway certificate, CA roots and live check required")
	}
	leaf, err := x509.ParseCertificate(cfg.Certificate.Certificate[0])
	if err != nil || len(leaf.URIs) != 1 || leaf.URIs[0].String() != ingress.GatewayIdentity {
		return nil, errors.New("workerlink: gateway certificate must carry the gateway identity")
	}
	if !hasUsage(leaf, x509.ExtKeyUsageServerAuth) {
		return nil, errors.New("workerlink: gateway certificate lacks server use; reissue it (ADR-120)")
	}
	if cfg.MaxStreams <= 0 {
		cfg.MaxStreams = DefaultMaxStreams
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	g := &Gateway{
		cfg: cfg, pending: make(chan struct{}, MaxPendingHandshakes), checks: make(chan struct{}, MaxLiveChecks),
		sources: map[string]int{}, links: map[string][]*link{},
	}
	roots := cfg.Roots
	g.tls = &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cfg.Certificate},
		ClientAuth:   tls.RequireAnyClientCert,
		VerifyConnection: func(state tls.ConnectionState) error {
			identity, err := ingress.PeerIdentity(state, roots, x509.ExtKeyUsageClientAuth)
			if err != nil {
				return err
			}
			if !ingress.IsWorkerIdentity(identity) {
				return errors.New("workerlink: peer is not a worker epoch")
			}
			return nil
		},
	}
	return g, nil
}

func hasUsage(cert *x509.Certificate, usage x509.ExtKeyUsage) bool {
	for _, u := range cert.ExtKeyUsage {
		if u == usage {
			return true
		}
	}
	return false
}

// Serve accepts worker links on listener until it is closed. It returns nil after Close.
func (g *Gateway) Serve(listener net.Listener) error {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		_ = listener.Close()
		return net.ErrClosed
	}
	g.listeners = append(g.listeners, listener)
	g.mu.Unlock()
	for {
		conn, err := listener.Accept()
		if err != nil {
			if g.isClosed() || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("workerlink: accept: %w", err)
		}
		source := sourceOf(conn)
		if !g.takeSource(source) {
			_ = conn.Close() // shed: this source already holds its share of handshakes
			continue
		}
		select {
		case g.pending <- struct{}{}:
			go g.accept(conn, source)
		default:
			g.releaseSource(source)
			_ = conn.Close() // shed: too many unauthenticated handshakes in flight
		}
	}
}

func (g *Gateway) isClosed() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.closed
}

func sourceOf(conn net.Conn) string {
	host, _, err := net.SplitHostPort(conn.RemoteAddr().String())
	if err != nil {
		return conn.RemoteAddr().String()
	}
	return host
}

func (g *Gateway) takeSource(source string) bool {
	g.sourceMu.Lock()
	defer g.sourceMu.Unlock()
	if g.sources[source] >= MaxPendingPerSource {
		return false
	}
	g.sources[source]++
	return true
}

func (g *Gateway) releaseSource(source string) {
	g.sourceMu.Lock()
	defer g.sourceMu.Unlock()
	if g.sources[source]--; g.sources[source] <= 0 {
		delete(g.sources, source)
	}
}

// accept authenticates one link and registers it. The handshake holds a pending slot; the
// live check that follows holds a separate check slot.
func (g *Gateway) accept(conn net.Conn, source string) {
	identity, tlsConn, expires, err := g.authenticate(conn, source)
	if err != nil {
		g.cfg.Logger.Debug("worker link refused", "remote", conn.RemoteAddr().String(), "error", err)
		_ = conn.Close()
		return
	}
	session, err := yamux.Client(tlsConn, sessionConfig(g.cfg.MaxStreams))
	if err != nil {
		_ = tlsConn.Close()
		return
	}
	l := &link{session: session, slots: make(chan struct{}, g.cfg.MaxStreams)}
	if !g.register(identity, l) {
		_ = session.Close()
		return
	}
	g.cfg.Logger.Info("worker link up", "identity", identity)
	go g.watch(identity, l, expires)
	// Only the gateway opens streams: a worker that opens one loses the link.
	go func() {
		if stream, err := session.Accept(); err == nil {
			_ = stream.Close()
			g.cfg.Logger.Warn("worker opened a stream; link closed", "identity", identity)
			_ = session.Close()
		}
	}()
	<-session.CloseChan()
	g.deregister(identity, l)
	g.cfg.Logger.Info("worker link down", "identity", identity)
}

func (g *Gateway) authenticate(conn net.Conn, source string) (string, *tls.Conn, time.Time, error) {
	ctx, cancel := context.WithTimeout(context.Background(), HandshakeTimeout)
	defer cancel()
	tlsConn := tls.Server(conn, g.tls)
	err := tlsConn.HandshakeContext(ctx)
	<-g.pending
	g.releaseSource(source)
	if err != nil {
		return "", nil, time.Time{}, err
	}
	state := tlsConn.ConnectionState()
	identity, err := ingress.PeerIdentity(state, g.cfg.Roots, x509.ExtKeyUsageClientAuth)
	if err != nil {
		return "", nil, time.Time{}, err
	}
	select {
	case g.checks <- struct{}{}:
	default:
		return "", nil, time.Time{}, errors.New("workerlink: too many live checks in flight")
	}
	err = g.cfg.Live(ctx, identity)
	<-g.checks
	if err != nil {
		return "", nil, time.Time{}, fmt.Errorf("workerlink: epoch not live: %w", err)
	}
	return identity, tlsConn, state.PeerCertificates[0].NotAfter, nil
}

// watch closes a link when its worker certificate expires or its epoch stops being live.
func (g *Gateway) watch(identity string, l *link, expires time.Time) {
	expiry := time.NewTimer(time.Until(expires))
	defer expiry.Stop()
	recheck := time.NewTicker(LiveRecheck)
	defer recheck.Stop()
	for {
		select {
		case <-l.session.CloseChan():
			return
		case <-expiry.C:
			g.cfg.Logger.Info("worker link certificate expired", "identity", identity)
			_ = l.session.Close()
			return
		case <-recheck.C:
			ctx, cancel := context.WithTimeout(context.Background(), HandshakeTimeout)
			err := g.cfg.Live(ctx, identity)
			cancel()
			if err != nil && !errors.Is(err, context.DeadlineExceeded) {
				g.cfg.Logger.Info("worker link epoch ended", "identity", identity, "error", err)
				_ = l.session.Close()
				return
			}
		}
	}
}

func sessionConfig(maxStreams int) *yamux.Config {
	cfg := yamux.DefaultConfig()
	cfg.AcceptBacklog = maxStreams
	cfg.EnableKeepAlive = true
	cfg.KeepAliveInterval = KeepAliveInterval
	cfg.ConnectionWriteTimeout = KeepAliveTimeout
	cfg.MaxStreamWindowSize = StreamWindow
	cfg.StreamOpenTimeout = StreamOpenTimeout
	cfg.LogOutput = io.Discard
	return cfg
}

func (g *Gateway) register(identity string, l *link) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return false
	}
	links := append(g.links[identity], l)
	for len(links) > MaxLinksPerIdentity {
		_ = links[0].session.Close() // deregistered by its own accept goroutine
		links = links[1:]
	}
	g.links[identity] = links
	return true
}

func (g *Gateway) deregister(identity string, l *link) {
	g.mu.Lock()
	defer g.mu.Unlock()
	links := g.links[identity]
	kept := make([]*link, 0, len(links))
	for _, other := range links {
		if other != l {
			kept = append(kept, other)
		}
	}
	if len(kept) == 0 {
		delete(g.links, identity)
		return
	}
	g.links[identity] = kept
}

// Has reports whether the gateway holds a live link to identity.
func (g *Gateway) Has(identity string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, l := range g.links[identity] {
		if !l.session.IsClosed() {
			return true
		}
	}
	return false
}

// Dial opens one stream to identity, newest link first. A link with a free stream slot is
// used at once; when every slot is busy it waits on the newest link for up to
// StreamOpenTimeout or until ctx ends. Every failure wraps ErrNoLink. It satisfies
// ingress.StreamDialer.
func (g *Gateway) Dial(ctx context.Context, identity string) (net.Conn, error) {
	g.mu.Lock()
	links := append([]*link(nil), g.links[identity]...)
	g.mu.Unlock()
	var last error = ErrNoLink
	for i := len(links) - 1; i >= 0; i-- {
		l := links[i]
		if l.session.IsClosed() {
			continue
		}
		select {
		case l.slots <- struct{}{}:
		default:
			continue
		}
		conn, err := open(l)
		if err == nil {
			return conn, nil
		}
		last = err // a draining (GoAway) or broken link: try an older one
	}
	for i := len(links) - 1; i >= 0; i-- {
		l := links[i]
		if l.session.IsClosed() {
			continue
		}
		wait := time.NewTimer(StreamOpenTimeout)
		select {
		case l.slots <- struct{}{}:
			wait.Stop()
		case <-l.session.CloseChan():
			wait.Stop()
			continue
		case <-wait.C:
			return nil, fmt.Errorf("%w: every stream slot is busy", ErrNoLink)
		case <-ctx.Done():
			wait.Stop()
			return nil, fmt.Errorf("%w: %w", ErrNoLink, ctx.Err())
		}
		conn, err := open(l)
		if err == nil {
			return conn, nil
		}
		last = err
	}
	return nil, last
}

// open opens a stream on l, whose slot the caller already took.
func open(l *link) (net.Conn, error) {
	stream, err := l.session.OpenStream()
	if err != nil {
		<-l.slots
		return nil, fmt.Errorf("%w: %w", ErrNoLink, err)
	}
	return &slotConn{Conn: stream, release: func() { <-l.slots }}, nil
}

// Revoke closes every link of identity, for an epoch the control plane ended.
func (g *Gateway) Revoke(identity string) {
	g.mu.Lock()
	links := append([]*link(nil), g.links[identity]...)
	g.mu.Unlock()
	for _, l := range links {
		_ = l.session.Close()
	}
}

// Close stops the listeners and closes every link.
func (g *Gateway) Close() error {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return nil
	}
	g.closed = true
	listeners := g.listeners
	var sessions []*yamux.Session
	for _, links := range g.links {
		for _, l := range links {
			sessions = append(sessions, l.session)
		}
	}
	g.mu.Unlock()
	for _, listener := range listeners {
		_ = listener.Close()
	}
	for _, session := range sessions {
		_ = session.Close()
	}
	return nil
}

// slotConn releases its link's stream slot once, on Close.
type slotConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *slotConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}
