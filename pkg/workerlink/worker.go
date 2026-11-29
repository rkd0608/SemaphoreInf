package workerlink

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/semaphoreinf/platform/pkg/ingress"
)

// Redial bounds (ADR-120 decision 5).
const (
	MinBackoff = 250 * time.Millisecond
	MaxBackoff = 5 * time.Second
	// rotationCheck is how often a link checks whether the worker moved to a new epoch.
	rotationCheck = time.Second
	// MaxDrain bounds how long a rotated-out epoch's link stays open for its streams.
	MaxDrain = 10 * time.Minute
	// stableLink is how long a link must stay up before the redial backoff resets. A gateway
	// refuses a worker (dead epoch, shed handshake) only after the TLS 1.3 client side has
	// finished, so a dial that "succeeds" and dies at once must still back off.
	stableLink = 10 * time.Second
)

// Credential returns the current epoch certificate, the CA roots and the epoch identity; ok
// is false before the first epoch is installed. ingress.Worker.LinkCredential satisfies it.
type Credential func() (cert *tls.Certificate, roots *x509.CertPool, identity string, ok bool)

// WorkerConfig configures a worker's outbound links.
type WorkerConfig struct {
	// Gateways overrides discovery with a fixed list of worker-link addresses.
	// When empty, SetEpochGateways supplies the addresses for each joined epoch.
	Gateways   []string
	Credential Credential
	Logger     *slog.Logger
}

// Worker keeps one link per gateway open for the current epoch and hands the gateway-opened
// streams to an HTTP server: it is the server's net.Listener. Serve it with
// http.Server{ConnContext: ConnContext} so the ingress knows each request came over a link.
type Worker struct {
	cfg    WorkerConfig
	conns  chan net.Conn
	done   chan struct{}
	once   sync.Once
	dialer func(ctx context.Context, address string, cert *tls.Certificate, roots *x509.CertPool) (net.Conn, error)
	mu     sync.Mutex
	epoch  epochGateways
	update chan struct{}
}

type epochGateways struct {
	identity  string
	addresses []string
}

// ValidateGateways copies the configured host:port list, dropping repeated addresses.
func ValidateGateways(addresses []string) ([]string, error) {
	var gateways []string
	seen := make(map[string]bool, len(addresses))
	for _, address := range addresses {
		host, port, err := net.SplitHostPort(address)
		n, portErr := strconv.Atoi(port)
		if err != nil || portErr != nil || n < 1 || n > 65535 || host == "" ||
			strings.ContainsAny(host, " /?#@\\\t\r\n\x00") {
			return nil, fmt.Errorf("workerlink: expected a gateway host and numeric port in %q", address)
		}
		gateway := net.JoinHostPort(host, strconv.Itoa(n))
		if !seen[gateway] {
			seen[gateway] = true
			gateways = append(gateways, gateway)
		}
	}
	return gateways, nil
}

// NewWorker validates the configuration.
func NewWorker(cfg WorkerConfig) (*Worker, error) {
	if cfg.Credential == nil {
		return nil, errors.New("workerlink: a credential source is required")
	}
	gateways, err := ValidateGateways(cfg.Gateways)
	if err != nil {
		return nil, err
	}
	cfg.Gateways = gateways
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Worker{cfg: cfg, conns: make(chan net.Conn), done: make(chan struct{}),
		dialer: dialGateway, update: make(chan struct{}, 1)}, nil
}

// SetEpochGateways publishes the gateway list from an authenticated join. The new addresses
// can only use this epoch's certificate. The previous epoch stops accepting streams and drains.
func (w *Worker) SetEpochGateways(identity string, addresses []string) error {
	if !ingress.IsWorkerIdentity(identity) {
		return errors.New("workerlink: gateway discovery requires a worker epoch identity")
	}
	gateways, err := ValidateGateways(addresses)
	if err != nil {
		return err
	}
	if len(gateways) == 0 {
		return errors.New("workerlink: the control plane returned no gateway link addresses")
	}
	w.mu.Lock()
	w.epoch = epochGateways{identity: identity, addresses: gateways}
	w.mu.Unlock()
	select {
	case w.update <- struct{}{}:
	default:
	}
	return nil
}

// Run keeps the links up until ctx ends or the worker is closed.
func (w *Worker) Run(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-w.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	var wg sync.WaitGroup
	start := func(epochCtx context.Context, addresses []string, expectedIdentity string) {
		for _, address := range addresses {
			wg.Go(func() { w.keep(ctx, epochCtx, address, expectedIdentity) })
		}
	}
	if len(w.cfg.Gateways) != 0 {
		start(ctx, w.cfg.Gateways, "")
	} else {
		w.runEpochs(ctx, start)
	}
	wg.Wait()
}

func (w *Worker) runEpochs(ctx context.Context, start func(context.Context, []string, string)) {
	stop := func() {}
	defer func() { stop() }()
	var previous string
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.update:
			w.mu.Lock()
			next := w.epoch
			w.mu.Unlock()
			if next.identity == previous {
				continue
			}
			stop()
			var epochCtx context.Context
			epochCtx, stop = context.WithCancel(ctx)
			start(epochCtx, next.addresses, next.identity)
			previous = next.identity
		}
	}
}

// keep dials one gateway, serves the link until it ends or the epoch rotates, and redials
// with jittered exponential backoff.
func (w *Worker) keep(ctx, epochCtx context.Context, address, expectedIdentity string) {
	backoff := MinBackoff
	for epochCtx.Err() == nil {
		cert, roots, identity, ok := w.cfg.Credential()
		if !ok || (expectedIdentity != "" && identity != expectedIdentity) {
			sleep(epochCtx, MinBackoff)
			continue
		}
		conn, err := w.dialer(epochCtx, address, cert, roots)
		if err != nil {
			w.cfg.Logger.Debug("worker link dial failed", "gateway", address, "error", err)
			sleep(epochCtx, jitter(backoff))
			backoff = min(2*backoff, MaxBackoff)
			continue
		}
		if epochCtx.Err() != nil {
			_ = conn.Close()
			return
		}
		session, err := yamux.Server(conn, sessionConfig(DefaultMaxStreams))
		if err != nil {
			_ = conn.Close()
			sleep(epochCtx, jitter(backoff))
			backoff = min(2*backoff, MaxBackoff)
			continue
		}
		started := time.Now()
		w.cfg.Logger.Debug("worker link up", "gateway", address, "identity", identity)
		rotated := w.serve(ctx, epochCtx, session, identity)
		switch {
		case rotated:
			backoff = MinBackoff // the next epoch links at once
		case time.Since(started) >= stableLink:
			backoff = MinBackoff
			sleep(epochCtx, jitter(backoff))
		default:
			sleep(epochCtx, jitter(backoff))
			backoff = min(2*backoff, MaxBackoff)
		}
	}
}

// serve hands the link's streams to Accept until the link closes, ctx ends or the epoch
// rotates (it then reports true). A rotated-out link stops taking new streams (GoAway) and
// closes once its streams end, after MaxDrain, or when ctx ends.
func (w *Worker) serve(ctx, epochCtx context.Context, session *yamux.Session, identity string) bool {
	go func() {
		for {
			stream, err := session.Accept()
			if err != nil {
				return
			}
			select {
			case w.conns <- &linkConn{Conn: stream}:
			case <-w.done:
				_ = stream.Close()
				return
			case <-session.CloseChan():
				_ = stream.Close()
				return
			case <-ctx.Done():
				_ = stream.Close()
				return
			}
		}
	}()
	ticker := time.NewTicker(rotationCheck)
	defer ticker.Stop()
	for {
		select {
		case <-session.CloseChan():
			return false
		case <-epochCtx.Done():
			if ctx.Err() != nil {
				_ = session.Close()
				return false
			}
			_ = session.GoAway()
			go drain(ctx, session)
			return true
		case <-ticker.C:
			if _, _, current, ok := w.cfg.Credential(); ok && current != identity {
				_ = session.GoAway()
				go drain(ctx, session)
				return true
			}
		}
	}
}

func drain(ctx context.Context, session *yamux.Session) {
	deadline := time.Now().Add(MaxDrain)
	for session.NumStreams() > 0 && time.Now().Before(deadline) && !session.IsClosed() && ctx.Err() == nil {
		sleep(ctx, rotationCheck)
	}
	_ = session.Close()
}

// dialGateway opens the link's TCP and TLS connection. The worker accepts only a server
// certificate for the gateway identity from the ingress CA.
func dialGateway(ctx context.Context, address string, cert *tls.Certificate, roots *x509.CertPool) (net.Conn, error) {
	dialer := &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: HandshakeTimeout, KeepAlive: 30 * time.Second},
		Config: &tls.Config{
			MinVersion:         tls.VersionTLS13,
			Certificates:       []tls.Certificate{*cert},
			InsecureSkipVerify: true, // #nosec G402 -- VerifyConnection checks the chain and identity.
			VerifyConnection: func(state tls.ConnectionState) error {
				return ingress.VerifyPeer(state, roots, x509.ExtKeyUsageServerAuth, ingress.GatewayIdentity)
			},
		},
	}
	ctx, cancel := context.WithTimeout(ctx, HandshakeTimeout)
	defer cancel()
	return dialer.DialContext(ctx, "tcp", address)
}

// Accept returns the next gateway-opened stream.
func (w *Worker) Accept() (net.Conn, error) {
	select {
	case conn := <-w.conns:
		return conn, nil
	case <-w.done:
		return nil, net.ErrClosed
	}
}

// Close stops Accept and Run.
func (w *Worker) Close() error {
	w.once.Do(func() { close(w.done) })
	return nil
}

// Addr names the link listener; it has no routable address.
func (w *Worker) Addr() net.Addr { return linkAddr{} }

type linkAddr struct{}

func (linkAddr) Network() string { return "workerlink" }
func (linkAddr) String() string  { return "workerlink" }

// linkConn marks a stream that arrived over a verified link.
type linkConn struct{ net.Conn }

// ConnContext marks the request context of a link stream for the ingress (ingress.OnLink).
// Use it as the http.Server ConnContext of the server that serves a Worker.
func ConnContext(ctx context.Context, conn net.Conn) context.Context {
	if _, ok := conn.(*linkConn); ok {
		return ingress.WithLink(ctx)
	}
	return ctx
}

func sleep(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
}

// jitter spreads redials over [d/2, d) so a gateway restart does not get every worker at once.
func jitter(d time.Duration) time.Duration {
	half := d / 2
	return half + rand.N(half+1)
}
