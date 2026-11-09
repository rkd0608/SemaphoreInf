package gateway

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// AppAuthority is the control-plane contract; the gateway never launches replicas.
type AppAuthority interface {
	Acquire(context.Context, string, string) (appcontrol.Lease, error)
	Connected(context.Context, appcontrol.Lease) error
	Release(context.Context, appcontrol.Lease, string, bool) error
}

// AppSessionWatcher is optional: a durable authority can end a live session (for example
// replica_lost or authority_lost) by cancelling the context it returns, with SessionEnded as cause.
type AppSessionWatcher interface {
	Watch(context.Context, appcontrol.Lease) (context.Context, context.CancelFunc)
}

// AppAuthenticator resolves a bearer key to its tenant (for example from a durable key store).
// When set, it replaces static Policies; app ownership is then the authority's to enforce.
type AppAuthenticator interface {
	Authenticate(ctx context.Context, key string) (tenant string, err error)
}
type AppPolicy struct {
	TenantID, Token string
	Apps            []string
}
type AppProxyConfig struct {
	Authority       AppAuthority
	Policies        []AppPolicy
	Authenticator   AppAuthenticator
	MaxMessageBytes int64
	CleanupTimeout  time.Duration
	Logger          *slog.Logger
}
type AppProxy struct {
	cfg    AppProxyConfig
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

func NewAppProxy(cfg AppProxyConfig) (*AppProxy, error) {
	if cfg.Authority == nil || (len(cfg.Policies) == 0) == (cfg.Authenticator == nil) {
		return nil, errors.New("app proxy: authority and exactly one of tenant policies or authenticator required")
	}
	if cfg.MaxMessageBytes == 0 {
		cfg.MaxMessageBytes = 16 << 20
	}
	if cfg.MaxMessageBytes < 1 {
		return nil, errors.New("app proxy: invalid message bound")
	}
	if cfg.CleanupTimeout == 0 {
		cfg.CleanupTimeout = 5 * time.Minute
	}
	if cfg.CleanupTimeout < time.Second {
		return nil, errors.New("app proxy: invalid cleanup timeout")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	policies := make([]AppPolicy, 0, len(cfg.Policies))
	tokens := map[string]bool{}
	for _, policy := range cfg.Policies {
		if policy.TenantID == "" || len(policy.Token) < 32 || len(policy.Apps) == 0 || tokens[policy.Token] {
			return nil, errors.New("app proxy: invalid tenant policy")
		}
		tokens[policy.Token] = true
		policy.Apps = append([]string(nil), policy.Apps...)
		policies = append(policies, policy)
	}
	cfg.Policies = policies
	ctx, cancel := context.WithCancel(context.Background())
	return &AppProxy{cfg: cfg, ctx: ctx, cancel: cancel}, nil
}

func (p *AppProxy) Close(ctx context.Context) error {
	p.mu.Lock()
	p.closed = true
	p.cancel()
	p.mu.Unlock()
	done := make(chan struct{})
	go func() { p.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *AppProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		http.Error(w, "gateway closed", http.StatusServiceUnavailable)
		return
	}
	p.wg.Add(1)
	p.mu.Unlock()
	defer p.wg.Done()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(p.ctx, cancel)
	defer stop()
	app := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/apps/"), "/sessions")
	if r.Method != http.MethodGet || r.URL.Path != "/v1/apps/"+app+"/sessions" || app == "" || strings.Contains(app, "/") {
		http.NotFound(w, r)
		return
	}
	tenant := ""
	token := sha256.Sum256([]byte(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")))
	if p.cfg.Authenticator != nil && strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		if resolved, err := p.cfg.Authenticator.Authenticate(ctx, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")); err == nil {
			tenant = resolved
		}
	} else if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		for _, policy := range p.cfg.Policies {
			want := sha256.Sum256([]byte(policy.Token))
			if subtle.ConstantTimeCompare(token[:], want[:]) == 1 {
				for _, allowed := range policy.Apps {
					if allowed == app {
						tenant = policy.TenantID
					}
				}
			}
		}
	}
	if tenant == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	// Refuse ordinary HTTP before allocating a model session.
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") || r.Header.Get("Sec-WebSocket-Version") != "13" || r.Header.Get("Sec-WebSocket-Key") == "" {
		http.Error(w, "WebSocket upgrade required", http.StatusBadRequest)
		return
	}
	lease, err := p.cfg.Authority.Acquire(ctx, tenant, app)
	if err != nil {
		code := http.StatusServiceUnavailable
		if errors.Is(err, appcontrol.ErrQueueFull) {
			code = http.StatusTooManyRequests
		}
		if errors.Is(err, appcontrol.ErrUnknownApp) {
			code = http.StatusNotFound
		}
		if errors.Is(err, appcontrol.ErrUnsupportedProtocol) {
			code = http.StatusNotImplemented
		}
		w.Header().Set("Retry-After", "1")
		http.Error(w, err.Error(), code)
		return
	}
	if watcher, ok := p.cfg.Authority.(AppSessionWatcher); ok {
		var stopWatch context.CancelFunc
		ctx, stopWatch = watcher.Watch(ctx, lease)
		defer stopWatch()
	}
	touched := false
	reason := "handshake_failed"
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), p.cfg.CleanupTimeout)
		defer done()
		if err := p.cfg.Authority.Release(cleanup, lease, reason, touched); err != nil {
			p.cfg.Logger.Error("app session release unconfirmed", "session", lease.SessionID, "app", lease.App, "error", err)
		}
	}()
	upstreamURL, err := url.Parse(lease.Endpoint)
	if err != nil || (upstreamURL.Scheme != "http" && upstreamURL.Scheme != "https") {
		http.Error(w, "invalid app endpoint", http.StatusBadGateway)
		return
	}
	if upstreamURL.Scheme == "http" {
		upstreamURL.Scheme = "ws"
	} else {
		upstreamURL.Scheme = "wss"
	}
	upstreamURL.RawQuery = r.URL.RawQuery
	var offered []string
	for _, value := range strings.Split(r.Header.Get("Sec-WebSocket-Protocol"), ",") {
		if value = strings.TrimSpace(value); value != "" {
			offered = append(offered, value)
		}
	}
	touched = true
	dialCtx, dialCancel := context.WithTimeout(ctx, 10*time.Second)
	upstream, response, err := websocket.Dial(dialCtx, upstreamURL.String(), &websocket.DialOptions{Subprotocols: offered})
	dialCancel()
	if err != nil {
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
		http.Error(w, "app connection unavailable", http.StatusBadGateway)
		return
	}
	defer upstream.CloseNow()
	var selected []string
	if subprotocol := upstream.Subprotocol(); subprotocol != "" {
		selected = []string{subprotocol}
	}
	w.Header().Set("X-Semaphore-Session-ID", lease.SessionID)
	client, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: selected})
	if err != nil {
		return
	}
	defer client.CloseNow()
	if err := p.cfg.Authority.Connected(ctx, lease); err != nil {
		_ = client.Close(websocket.StatusInternalError, "session authority unavailable")
		return
	}
	reason = p.relay(ctx, client, upstream, lease)
}

type appRelayResult struct {
	side string
	err  error
}
type activityWriter struct {
	writer io.Writer
	touch  func()
}

func (w activityWriter) Write(data []byte) (int, error) {
	n, err := w.writer.Write(data)
	if n > 0 {
		w.touch()
	}
	return n, err
}

func (p *AppProxy) relay(parent context.Context, client, upstream *websocket.Conn, lease appcontrol.Lease) string {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	client.SetReadLimit(p.cfg.MaxMessageBytes)
	upstream.SetReadLimit(p.cfg.MaxMessageBytes)
	var last atomic.Int64
	started := time.Now()
	activity := make(chan struct{}, 1)
	touch := func() {
		last.Store(time.Since(started).Nanoseconds())
		select {
		case activity <- struct{}{}:
		default:
		}
	}
	done := make(chan appRelayResult, 2)
	copyMessages := func(side string, source, dest *websocket.Conn) {
		buffer := make([]byte, 32*1024)
		for {
			kind, reader, err := source.Reader(ctx)
			if err != nil {
				done <- appRelayResult{side, err}
				return
			}
			touch()
			writer, err := dest.Writer(ctx, kind)
			if err == nil {
				_, err = io.CopyBuffer(activityWriter{writer, touch}, reader, buffer)
				closeErr := writer.Close()
				if err == nil {
					err = closeErr
				}
			}
			if err != nil {
				done <- appRelayResult{side, err}
				return
			}
		}
	}
	go copyMessages("client", client, upstream)
	go copyMessages("upstream", upstream, client)
	idle := time.NewTimer(lease.IdleTimeout)
	defer idle.Stop()
	maximum := time.NewTimer(lease.MaxDuration)
	defer maximum.Stop()
	reason := "closed"
	received := 0
loop:
	for {
		select {
		case result := <-done:
			received++
			if websocket.CloseStatus(result.err) != websocket.StatusNormalClosure && websocket.CloseStatus(result.err) != websocket.StatusGoingAway {
				reason = result.side + "_disconnected"
			}
			break loop
		case <-activity:
			if !idle.Stop() {
				select {
				case <-idle.C:
				default:
				}
			}
			idle.Reset(lease.IdleTimeout)
		case <-idle.C:
			remaining := lease.IdleTimeout - (time.Since(started) - time.Duration(last.Load()))
			if remaining > 0 {
				idle.Reset(remaining)
			} else {
				reason = "idle_timeout"
				break loop
			}
		case <-maximum.C:
			reason = "max_duration"
			break loop
		case <-ctx.Done():
			reason = "gateway_shutdown"
			var ended appcontrol.SessionEnded
			if errors.As(context.Cause(ctx), &ended) {
				reason = ended.Reason
			}
			break loop
		}
	}
	cancel()
	_ = client.CloseNow()
	_ = upstream.CloseNow()
	for received < 2 {
		<-done
		received++
	}
	return reason
}
