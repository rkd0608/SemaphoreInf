package gateway

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/ingress"
)

// AppAuthority is the control-plane contract; the gateway never launches replicas.
type AppAuthority interface {
	Acquire(context.Context, string, string) (appcontrol.Lease, error)
	Connected(context.Context, appcontrol.Lease) error
	Release(context.Context, appcontrol.Lease, string, bool) error
}

// AppUpstreamAuthority persists possible upstream contact before the proxy starts a dial.
type AppUpstreamAuthority interface {
	BeginUpstream(context.Context, appcontrol.Lease, time.Duration) error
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

// AppGrantAuthority redeems a scoped credential and reserves the slot atomically.
type AppGrantAuthority interface {
	AcquireGrant(context.Context, string, string) (appcontrol.Lease, error)
}

const grantSubprotocolPrefix = "sema-grant."

type AppPolicy struct {
	TenantID, Token string
	Apps            []string
}

// AppIngressDialer supplies the mutual TLS client configuration for one worker identity.
type AppIngressDialer interface {
	TLSConfig(identity string) *tls.Config
}

type AppProxyConfig struct {
	Authority AppAuthority
	// Ingress is required to reach replicas whose lease names an ingress identity.
	Ingress         AppIngressDialer
	Policies        []AppPolicy
	Authenticator   AppAuthenticator
	GrantAuthority  AppGrantAuthority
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
	grant, offered, code := websocketGrant(r)
	if code != 0 {
		http.Error(w, http.StatusText(code), code)
		return
	}
	var lease appcontrol.Lease
	var err error
	if grant != "" {
		if p.cfg.GrantAuthority == nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		lease, err = p.cfg.GrantAuthority.AcquireGrant(ctx, grant, app)
	} else {
		tenant := p.legacyTenant(ctx, r.Header.Get("Authorization"), app)
		if tenant == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") || r.Header.Get("Sec-WebSocket-Version") != "13" || r.Header.Get("Sec-WebSocket-Key") == "" {
			http.Error(w, "WebSocket upgrade required", http.StatusBadRequest)
			return
		}
		lease, err = p.cfg.Authority.Acquire(ctx, tenant, app)
	}
	if err != nil {
		code := http.StatusServiceUnavailable
		if errors.Is(err, appcontrol.ErrSessionGrant) {
			code = http.StatusUnauthorized
		}
		if errors.Is(err, appcontrol.ErrQueueFull) || errors.Is(err, appcontrol.ErrSessionQuota) {
			code = http.StatusTooManyRequests
		}
		if errors.Is(err, appcontrol.ErrUnknownApp) {
			code = http.StatusNotFound
		}
		if errors.Is(err, appcontrol.ErrUnsupportedProtocol) {
			code = http.StatusNotImplemented
		}
		if code == http.StatusServiceUnavailable || code == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "1")
		}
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
	dialOptions := &websocket.DialOptions{Subprotocols: offered}
	if lease.Ingress != nil {
		// Never fall back to plaintext or to an unverified worker for a bound replica.
		if p.cfg.Ingress == nil || upstreamURL.Scheme != "wss" {
			http.Error(w, "app ingress unavailable", http.StatusBadGateway)
			return
		}
		transport := &http.Transport{TLSClientConfig: p.cfg.Ingress.TLSConfig(lease.Ingress.Identity), ForceAttemptHTTP2: false}
		defer transport.CloseIdleConnections()
		dialOptions.HTTPClient = &http.Client{Transport: transport}
		dialOptions.HTTPHeader = http.Header{
			ingress.ReplicaHeader:    {lease.Ingress.Replica},
			ingress.GenerationHeader: {strconv.FormatInt(lease.Ingress.Generation, 10)},
		}
	}
	const dialTimeout = 10 * time.Second
	dialCtx, dialCancel := context.WithTimeout(ctx, dialTimeout)
	defer dialCancel()
	if authority, ok := p.cfg.Authority.(AppUpstreamAuthority); ok {
		if err := authority.BeginUpstream(dialCtx, lease, dialTimeout); err != nil {
			http.Error(w, "session authority unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	touched = true
	upstream, response, err := websocket.Dial(dialCtx, upstreamURL.String(), dialOptions)
	dialCancel()
	if err != nil {
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
		http.Error(w, "app connection unavailable", http.StatusBadGateway)
		return
	}
	defer func() { _ = upstream.CloseNow() }()
	var selected []string
	if subprotocol := upstream.Subprotocol(); subprotocol != "" {
		selected = []string{subprotocol}
	}
	w.Header().Set("X-Semaphore-Session-ID", lease.SessionID)
	client, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: selected})
	if err != nil {
		return
	}
	defer func() { _ = client.CloseNow() }()
	if err := p.cfg.Authority.Connected(ctx, lease); err != nil {
		_ = client.Close(websocket.StatusInternalError, "session authority unavailable")
		return
	}
	reason = p.relay(ctx, client, upstream, lease)
}

func (p *AppProxy) legacyTenant(ctx context.Context, authorization, app string) string {
	key, ok := strings.CutPrefix(authorization, "Bearer ")
	if !ok {
		return ""
	}
	if p.cfg.Authenticator != nil {
		tenant, err := p.cfg.Authenticator.Authenticate(ctx, key)
		if err == nil {
			return tenant
		}
		return ""
	}
	token := sha256.Sum256([]byte(key))
	for _, policy := range p.cfg.Policies {
		want := sha256.Sum256([]byte(policy.Token))
		if subtle.ConstantTimeCompare(token[:], want[:]) == 1 {
			for _, allowed := range policy.Apps {
				if allowed == app {
					return policy.TenantID
				}
			}
		}
	}
	return ""
}

// websocketGrant validates grant handshakes before they can consume credentials.
// Browser grants currently require a same-origin page, matching websocket.Accept.
func websocketGrant(r *http.Request) (string, []string, int) {
	var browserGrant string
	var offered []string
	for _, line := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, value := range strings.Split(line, ",") {
			value = strings.TrimSpace(value)
			if token, ok := strings.CutPrefix(value, grantSubprotocolPrefix); ok {
				if browserGrant != "" || !strings.HasPrefix(token, appcontrol.SessionGrantPrefix) {
					return "", nil, http.StatusBadRequest
				}
				browserGrant = token
			} else if value != "" {
				offered = append(offered, value)
			}
		}
	}
	headers := r.Header.Values("Authorization")
	grant := browserGrant
	for _, header := range headers {
		if token, ok := strings.CutPrefix(header, "Bearer "); ok && strings.HasPrefix(token, appcontrol.SessionGrantPrefix) {
			grant = token
		}
	}
	if grant == "" {
		return "", offered, 0
	}
	if (browserGrant != "" && len(headers) != 0) || len(headers) > 1 {
		return "", nil, http.StatusBadRequest
	}
	origins := r.Header.Values("Origin")
	if len(origins) > 1 || (browserGrant != "" && len(origins) == 0) {
		return "", nil, http.StatusForbidden
	}
	if len(origins) == 1 {
		origin, err := url.Parse(origins[0])
		if err != nil || origin.User != nil || origin.RawQuery != "" || origin.ForceQuery ||
			(origin.Scheme != "https" && origin.Scheme != "http") ||
			!strings.EqualFold(origin.Host, r.Host) || origin.Path != "" || origin.Fragment != "" {
			return "", nil, http.StatusForbidden
		}
	}
	keys := r.Header.Values("Sec-WebSocket-Key")
	versions := r.Header.Values("Sec-WebSocket-Version")
	if !r.ProtoAtLeast(1, 1) || !headerHasToken(r.Header.Values("Connection"), "upgrade") ||
		!headerHasToken(r.Header.Values("Upgrade"), "websocket") ||
		len(versions) != 1 || versions[0] != "13" || len(keys) != 1 {
		return "", nil, http.StatusBadRequest
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(keys[0]))
	if err != nil || len(key) != 16 {
		return "", nil, http.StatusBadRequest
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return "", nil, http.StatusBadRequest
	}
	for name, values := range query {
		if strings.Contains(name, grant) || strings.EqualFold(name, "session_grant") {
			return "", nil, http.StatusBadRequest
		}
		for _, value := range values {
			if strings.Contains(value, grant) {
				return "", nil, http.StatusBadRequest
			}
		}
	}
	for _, protocol := range offered {
		if strings.Contains(protocol, grant) || strings.IndexFunc(protocol, func(c rune) bool {
			return c <= ' ' || c >= 127 || strings.ContainsRune("()<>@,;:\\\"/[]?={}", c)
		}) >= 0 {
			return "", nil, http.StatusBadRequest
		}
	}
	return grant, offered, 0
}

func headerHasToken(lines []string, want string) bool {
	for _, line := range lines {
		for _, part := range strings.Split(line, ",") {
			if strings.EqualFold(strings.TrimSpace(part), want) {
				return true
			}
		}
	}
	return false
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
