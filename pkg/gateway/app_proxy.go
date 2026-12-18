package gateway

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/ingress"
	"github.com/semaphoreinf/platform/pkg/realtime"
)

// AppAuthority is the control-plane contract; the gateway never launches replicas.
type AppAuthority interface {
	Acquire(context.Context, string, string) (appcontrol.Lease, error)
	Connected(context.Context, appcontrol.Lease) error
	Release(context.Context, appcontrol.Lease, string, bool) error
}

// AppDispatchAuthority is optional: it starts the usage clock at an earlier moment on this
// gateway's clock (the request's dispatch to the replica), committed only now. The authority
// bounds it to the session's admission and to the present.
type AppDispatchAuthority interface {
	ConnectedSince(context.Context, appcontrol.Lease, time.Time) error
}

// AppUpstreamAuthority persists possible upstream contact before the proxy starts a dial.
type AppUpstreamAuthority interface {
	BeginUpstream(context.Context, appcontrol.Lease, time.Duration) error
}

// AppResidentAuthority acknowledges runtime ownership before the first resident attachment.
type AppResidentAuthority interface {
	StartResident(context.Context, appcontrol.Lease) error
	ResumeResident(context.Context, string, string, string) (appcontrol.Lease, error)
}

// AppReplicaHealth is optional: it marks a replica suspect after a dial that never reached the
// app, so no gateway admits to it until it proves reachable again (ADR-093).
type AppReplicaHealth interface {
	ReplicaUnreachable(ctx context.Context, lease appcontrol.Lease, reason string) (marked bool, err error)
}

// AppRerouteAuthority is optional: it moves a never-connected session to another replica,
// keeping its session ID, grant and handshake clock (ADR-093).
type AppRerouteAuthority interface {
	Reroute(context.Context, appcontrol.Lease) (appcontrol.Lease, error)
}

// AppSessionWatcher is optional: a durable authority can end a live session (for example
// replica_lost or authority_lost) by cancelling the context it returns, with SessionEnded as cause.
type AppSessionWatcher interface {
	Watch(context.Context, appcontrol.Lease) (context.Context, context.CancelFunc)
}

// AppTimingAuthority is optional: it keeps the gateway's per-session measurements (ADR-107),
// once at the first app message and once, final, when the session ends.
type AppTimingAuthority interface {
	RecordTiming(context.Context, appcontrol.Lease, appcontrol.SessionTiming) error
}

// AppActivitySource is optional: it reports session activity outside the relayed WebSocket,
// such as WebRTC media through the session's relay, so live media keeps quiet signaling open.
type AppActivitySource interface {
	LastActivity(context.Context, appcontrol.Lease) (time.Time, bool)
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

type AppPolicy struct {
	TenantID, Token string
	Apps            []string
}

// AppIngressDialer supplies the mutual TLS client configuration for one worker identity.
type AppIngressDialer interface {
	TLSConfig(identity string) *tls.Config
}

// AppIngressPool is an optional AppIngressDialer extension: one shared transport per worker
// identity, and a background warm-up of one idle connection (plan 24 A3).
type AppIngressPool interface {
	Transport(identity string) *http.Transport
	Warm(endpoint, identity string, upgrade bool)
}

// ingressTransport returns the pooled transport for identity, or a fresh one the caller must
// release with the returned function. The pool is keyed by the epoch identity, so a
// connection is never reused across worker incarnations.
func (p *AppProxy) ingressTransport(identity string) (*http.Transport, func()) {
	if pool, ok := p.cfg.Ingress.(AppIngressPool); ok {
		return pool.Transport(identity), func() {}
	}
	transport := &http.Transport{TLSClientConfig: p.cfg.Ingress.TLSConfig(identity), ForceAttemptHTTP2: false}
	return transport, transport.CloseIdleConnections
}

// warmIngress refills the idle pool after a session took a pooled connection. upgrade warms
// the class WebSocket dials draw from.
func (p *AppProxy) warmIngress(lease appcontrol.Lease, upgrade bool) {
	if pool, ok := p.cfg.Ingress.(AppIngressPool); ok && lease.Ingress != nil {
		pool.Warm(lease.Endpoint, lease.Ingress.Identity, upgrade)
	}
}

type AppProxyConfig struct {
	Authority AppAuthority
	// Ingress is required to reach replicas whose lease names an ingress identity.
	Ingress        AppIngressDialer
	Policies       []AppPolicy
	Authenticator  AppAuthenticator
	GrantAuthority AppGrantAuthority
	// WebRTC, when set, serves WebRTC admission and attachment (CORE-03c).
	WebRTC          AppWebRTCAuthority
	MaxMessageBytes int64
	CleanupTimeout  time.Duration
	// AllowedOrigins lists browser origins ("https://app.example.com") permitted besides the
	// gateway's own. Origins are checked before admission for every credential carrier.
	AllowedOrigins []string
	// HandshakeTimeout bounds the upstream dial and the connected receipt after admission.
	HandshakeTimeout time.Duration
	// AdmissionTimeout, when positive, is a safety bound on waiting for the authority to
	// admit. Zero leaves admission to the authority, which waits only while capacity is coming
	// and up to the client's deadline (ADR-090).
	AdmissionTimeout time.Duration
	// CloseHandshakeTimeout bounds waiting for a peer to answer a relayed close frame.
	CloseHandshakeTimeout time.Duration
	Logger                *slog.Logger
	// Metrics, when set, records admission, setup and session timings (OPS-04).
	Metrics *AppMetrics
	// ServerTiming, when set, answers each admitted session with a Server-Timing header that
	// names its setup stages and their durations (plan 24 A1). It exposes internal hop timings
	// to the client, so it is for benchmarks and diagnosis, off by default.
	ServerTiming bool
}
type AppProxy struct {
	cfg            AppProxyConfig
	allowed        map[string]bool
	originPatterns []string
	ctx            context.Context
	cancel         context.CancelFunc
	mu             sync.Mutex
	closed         bool
	draining       bool
	wg             sync.WaitGroup
	// drainListeners run once when Drain begins (realtime going-away notices, ADR-151 §8.2).
	drainListeners []func()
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
	if cfg.HandshakeTimeout == 0 {
		cfg.HandshakeTimeout = 15 * time.Second
	}
	if cfg.HandshakeTimeout < time.Second || cfg.HandshakeTimeout > time.Minute {
		return nil, errors.New("app proxy: handshake timeout must be 1s-60s")
	}
	if cfg.CloseHandshakeTimeout == 0 {
		cfg.CloseHandshakeTimeout = time.Second
	}
	if cfg.CloseHandshakeTimeout < 10*time.Millisecond || cfg.CloseHandshakeTimeout > 10*time.Second {
		return nil, errors.New("app proxy: close handshake timeout must be 10ms-10s")
	}
	allowed, originPatterns, err := parseOriginList(cfg.AllowedOrigins)
	if err != nil {
		return nil, err
	}
	cfg.AllowedOrigins = append([]string(nil), cfg.AllowedOrigins...)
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
	return &AppProxy{cfg: cfg, allowed: allowed, originPatterns: originPatterns, ctx: ctx, cancel: cancel}, nil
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

// Drain refuses new requests with 503 and Retry-After, carrying no session ID, while requests
// already in progress, including relayed sessions, continue (ADR-094).
func (p *AppProxy) Drain() {
	p.mu.Lock()
	first := !p.draining
	p.draining = true
	listeners := append([]func(){}, p.drainListeners...)
	p.mu.Unlock()
	if first {
		for _, listener := range listeners {
			listener()
		}
	}
}

// onDrain registers f to run when Drain begins.
func (p *AppProxy) onDrain(f func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.drainListeners = append(p.drainListeners, f)
}

// enter registers one request with the proxy's drain and close accounting. It refuses when
// the proxy is closed or draining; done must be called when the request ends.
func (p *AppProxy) enter() (done func(), refused string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, "gateway closed"
	}
	if p.draining {
		return nil, "gateway draining"
	}
	p.wg.Add(1)
	return p.wg.Done, ""
}

// Idle waits until no request is in progress, or ctx ends. Call it after Drain or Close, so
// no request starts while it waits.
func (p *AppProxy) Idle(ctx context.Context) error {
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
	if p.closed || p.draining {
		message := "gateway closed"
		if !p.closed {
			message = "gateway draining"
		}
		p.mu.Unlock()
		w.Header().Set("Retry-After", "1")
		http.Error(w, message, http.StatusServiceUnavailable)
		return
	}
	p.wg.Add(1)
	p.mu.Unlock()
	defer p.wg.Done()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(p.ctx, cancel)
	defer stop()
	route, ok := parseAppRoute(r.URL.Path)
	if !ok || ((route.kind == routeWebRTCCreate || route.kind == routeWebRTCSignaling || route.kind == routeWebRTCResume) && p.cfg.WebRTC == nil) {
		http.NotFound(w, r)
		return
	}
	if route.kind == routeWebRTCCreate || route.kind == routeWebRTCResume {
		p.serveWebRTCAdmission(ctx, w, r, route)
		return
	}
	if route.kind == routeStream {
		p.serveStream(ctx, w, r, route)
		return
	}
	if r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	transport := transportWebSocket
	switch route.kind {
	case routeWebRTCSignaling:
		transport = transportWebRTCSignaling
	case routeResidentResume:
		transport = transportResidentResume
	}
	handshake, refused := parseAppHandshake(r, p.allowed)
	if refused != nil {
		p.cfg.Metrics.refusedRequest(transport, refused.status)
		http.Error(w, refused.reason, refused.status)
		return
	}
	// Admission waits only while capacity is coming, up to the client's own deadline and any
	// operator ceiling (ADR-090). A client that gives up cancels the request.
	waiting := ctx
	if handshake.maxWait > 0 {
		waiting = appcontrol.WithMaxWait(ctx, handshake.maxWait)
	}
	if p.cfg.AdmissionTimeout > 0 {
		var stop context.CancelFunc
		waiting, stop = context.WithTimeout(waiting, p.cfg.AdmissionTimeout)
		defer stop()
	}
	requested := p.cfg.Metrics.startAdmission()
	waiting, admissionTrace := p.admissionTrace(waiting)
	lease, err := p.admitSession(waiting, route, handshake)
	setup := newSessionSetup(requested)
	setup.record(setupAdmission, time.Since(requested))
	setup.recordAdmissionTrace(admissionTrace)
	p.cfg.Metrics.admitted(transport, err, requested)
	// One deadline covers the upstream dial and the connected receipt after admission.
	admit, admitDone := context.WithTimeout(ctx, p.cfg.HandshakeTimeout)
	defer admitDone()
	if errors.Is(err, errUnauthorized) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if err != nil {
		p.logAdmissionRefusal(route.app, transport, requested, err)
		writeAdmissionError(w, err, err.Error())
		return
	}
	p.serveAdmitted(ctx, admit, w, r, route, transport, handshake, lease, setup, nil)
}

// serveAdmitted dials the app for an admitted lease, accepts the client and relays until the
// session ends, then releases it. rt, when set, is a /v1/realtime session: it adds the claims
// headers, its own timers and billing, and settles after the release (ADR-151).
func (p *AppProxy) serveAdmitted(ctx, admit context.Context, w http.ResponseWriter, r *http.Request, route appRoute, transport string, handshake appHandshake, lease appcontrol.Lease, setup *sessionSetup, rt *realtimeSession) {
	admit, admitDone := context.WithCancel(admit)
	defer admitDone()
	if watcher, ok := p.cfg.Authority.(AppSessionWatcher); ok {
		var stopWatch context.CancelFunc
		ctx, stopWatch = watcher.Watch(ctx, lease)
		defer stopWatch()
		stopAdmitWatch := context.AfterFunc(ctx, admitDone)
		defer stopAdmitWatch()
	}
	touched := false
	reason := "handshake_failed"
	resuming := lease.AttachmentEpoch > 1
	if resuming {
		reason = appcontrol.ResidentReattachFailed
	}
	var timeline *relayTimeline
	timer, timed := p.cfg.Authority.(AppTimingAuthority)
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), p.cfg.CleanupTimeout)
		defer done()
		if timed && timeline != nil {
			// Before the release, so the session's end event carries the measurement.
			if err := timer.RecordTiming(cleanup, lease, timeline.timing(true)); err != nil {
				p.cfg.Logger.Debug("session timing not recorded", "session", lease.SessionID, "error", err)
			}
		}
		if err := p.cfg.Authority.Release(cleanup, lease, reason, touched); err != nil {
			p.cfg.Metrics.unconfirmedRelease()
			p.cfg.Logger.Error("app session release unconfirmed", "session", lease.SessionID, "app", lease.App, "error", err)
			return
		}
		rt.settle(cleanup)
	}()
	// A dial that never reached the app moves a new session once to another replica, inside
	// the same handshake deadline (ADR-093).
	var upstream *websocket.Conn
	var upstreamElapsed time.Duration
	rerouted := false
	for {
		var failure *upstreamFailure
		if rt != nil {
			// Claims name the session, so a moved session keeps them; only the lease changes.
			handshake.upstreamHeaders = rt.upstreamHeaders()
			handshake.keepRefusal = rt.test
		}
		upstream, upstreamElapsed, failure = p.dialUpstream(admit, r, handshake, lease, &touched, setup)
		if failure == nil {
			break
		}
		if failure.suspect != "" && ctx.Err() == nil {
			p.markSuspect(admit, lease, failure.suspect)
		}
		next, moved := p.reroute(ctx, admit, route, lease, failure, rerouted)
		if !moved {
			p.cfg.Metrics.setupFailed(failure.stage)
			if rt != nil && rt.test && failure.refusal != nil {
				failure.refusal.write(w)
				return
			}
			if rt != nil {
				// /v1/realtime answers every refusal in OpenAI's error shape (ADR-151 §7.1).
				writeRealtimeError(w, &realtime.Error{Status: failure.status, Code: "server_error", Message: failure.message, RetryAfter: time.Second})
				return
			}
			http.Error(w, failure.message, failure.status)
			return
		}
		// The moved session has not touched its new replica yet.
		lease, touched, rerouted = next, false, true
	}
	p.cfg.Metrics.upgradedUpstream(transport, lease.Ingress != nil, upstreamElapsed)
	p.cfg.Metrics.setupDone(transport, setup)
	defer func() { _ = upstream.CloseNow() }()
	var selected []string
	switch subprotocol := upstream.Subprotocol(); {
	case subprotocol != "":
		selected = []string{subprotocol}
	case handshake.browser:
		// Browsers fail a handshake that offered subprotocols but selected none. With no app
		// selection, answer with the reserved element: the grant or ticket is already redeemed
		// and single-use, and the page already holds it. It is never offered to the app.
		selected = []string{handshake.reserved}
	}
	w.Header().Set("X-Semaphore-Session-ID", lease.SessionID)
	p.addServerTiming(w.Header(), setup)
	if lease.ResumeGrant != "" {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set(appcontrol.ResumeGrantHeader, lease.ResumeGrant)
	}
	// The origin was already checked above; Accept repeats it as defense in depth.
	client, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: selected, OriginPatterns: p.originPatterns})
	if err != nil {
		p.cfg.Metrics.setupFailed(setupStageAccept)
		return
	}
	defer func() { _ = client.CloseNow() }()
	if err := p.cfg.Authority.Connected(admit, lease); err != nil {
		p.cfg.Metrics.setupFailed(setupStageConnectedCommit)
		if resuming {
			_ = client.Close(websocket.StatusInternalError, appcontrol.ResidentReattachFailed)
			return
		}
		_ = client.Close(websocket.StatusInternalError, "session authority unavailable")
		return
	}
	timeline = p.cfg.Metrics.sessionStarted()
	if timed {
		measured := lease
		timeline.onFirstOutput = func(time.Duration) {
			// Off the relay path: the first reply is shown live, before the session ends.
			go func() {
				record, done := context.WithTimeout(context.WithoutCancel(ctx), p.cfg.CleanupTimeout)
				defer done()
				if err := timer.RecordTiming(record, measured, timeline.timing(false)); err != nil {
					p.cfg.Logger.Debug("first output not recorded", "session", measured.SessionID, "error", err)
				}
			}()
		}
	}
	var hooks *relayHooks
	if rt != nil {
		hooks = rt.begin(ctx, lease)
		defer rt.stop()
	}
	reason, lease.PlaybackBoundary = p.relay(ctx, client, upstream, lease, timeline, hooks)
	p.cfg.Metrics.sessionEnded(reason, timeline)
}

var errUnauthorized = errors.New("unauthorized")

// admitSession reserves a slot with the one credential the route accepts: an attach ticket
// on the WebRTC signaling route, a grant or API key on the WebSocket session route.
func (p *AppProxy) admitSession(ctx context.Context, route appRoute, h appHandshake) (appcontrol.Lease, error) {
	switch {
	case route.kind == routeResidentResume:
		resident, ok := p.cfg.Authority.(AppResidentAuthority)
		if !ok || !appcontrol.ValidResumeGrant(h.key) {
			return appcontrol.Lease{}, errUnauthorized
		}
		return resident.ResumeResident(ctx, route.app, route.session, h.key)
	case route.kind == routeWebRTCSignaling:
		if h.ticket == "" {
			return appcontrol.Lease{}, errUnauthorized
		}
		return p.cfg.WebRTC.AttachWebRTC(ctx, h.ticket, route.app, route.session)
	case h.ticket != "":
		return appcontrol.Lease{}, errUnauthorized
	case h.grant != "":
		if p.cfg.GrantAuthority == nil {
			return appcontrol.Lease{}, errUnauthorized
		}
		return p.cfg.GrantAuthority.AcquireGrant(ctx, h.grant, route.app)
	}
	tenant := p.legacyTenant(ctx, h.key, route.app)
	if tenant == "" {
		return appcontrol.Lease{}, errUnauthorized
	}
	return p.cfg.Authority.Acquire(ctx, tenant, route.app)
}

// writeAdmissionError maps an admission outcome to its status. Overload asks to retry. A
// capacity refusal says why and when, in Retry-After and a JSON body (ADR-090).
func writeAdmissionError(w http.ResponseWriter, err error, message string) {
	var refusal *appcontrol.CapacityRefusal
	if errors.As(err, &refusal) || errors.Is(err, appcontrol.ErrOverloaded) {
		code, reason, seconds := appcontrol.AdmissionOverloaded, appcontrol.ErrOverloaded.Error(), 1
		if refusal != nil {
			code, reason = refusal.Code, "app capacity unavailable"
			seconds = max(1, int(math.Ceil(refusal.RetryAfter.Seconds())))
		}
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": false, "error": reason, "code": code, "retry_after_seconds": seconds,
		})
		return
	}
	var admitted *appcontrol.AdmittedRefusal
	if errors.As(err, &admitted) && appcontrol.ValidSessionID(admitted.SessionID) {
		// No retry hint in the body: a retry is a new session, not this one.
		w.Header().Set("X-Semaphore-Session-ID", admitted.SessionID)
		w.Header().Set("Retry-After", "1")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": message, "session_id": admitted.SessionID})
		return
	}
	code := http.StatusServiceUnavailable
	switch {
	case errors.Is(err, appcontrol.ErrSessionGrant):
		code = http.StatusUnauthorized
	case errors.Is(err, appcontrol.ErrQueueFull) || errors.Is(err, appcontrol.ErrSessionQuota):
		code = http.StatusTooManyRequests
	case errors.Is(err, appcontrol.ErrUnknownApp):
		code = http.StatusNotFound
	case errors.Is(err, appcontrol.ErrUnsupportedProtocol):
		code = http.StatusNotImplemented
	case errors.Is(err, appcontrol.ErrWrongTransport):
		code = http.StatusConflict
	case errors.Is(err, appcontrol.ErrResidentNotDetached):
		code = http.StatusConflict
	case errors.Is(err, appcontrol.ErrResidentStateLost):
		code = http.StatusGone
	}
	if code == http.StatusServiceUnavailable || code == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "1")
	}
	http.Error(w, message, code)
}

func (p *AppProxy) legacyTenant(ctx context.Context, key, app string) string {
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

// relayEnd reports the connection that ended a relay direction: the source on a read error,
// the destination on a write error.
type relayEnd struct {
	side  string
	err   error
	write bool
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

// statusUpstreamUnavailable is RFC 6455 registry code 1014 (Bad Gateway).
const statusUpstreamUnavailable = websocket.StatusBadGateway

// relay copies opaque messages both ways until one side closes or a platform bound ends the
// session. Memory per session is bounded by the read limit and one copy buffer per direction;
// a slow reader applies backpressure instead of growing a queue. A peer's close frame (code
// and reason) is forwarded to the other side; platform endings send a close with the reason.
func (p *AppProxy) relay(parent context.Context, client, upstream *websocket.Conn, lease appcontrol.Lease, timeline *relayTimeline, hooks *relayHooks) (string, *appcontrol.ResidentPlaybackBoundary) {
	// Cancelling a read context drops a coder/websocket connection without a close frame, so
	// the copiers run on their own context and stop only after the close handshakes.
	copyCtx, stopCopy := context.WithCancel(context.WithoutCancel(parent))
	defer stopCopy()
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
	// Each copier reports its first failure once. After a write failure it keeps draining its
	// source on copyCtx, so a later close handshake on that source is answered and can be
	// forced by cancelling copyCtx.
	done := make(chan relayEnd, 2)
	var playback *residentPlayback
	if lease.PlaybackAccounting {
		playback = &residentPlayback{epoch: lease.AttachmentEpoch}
	}
	var copiers sync.WaitGroup
	copyMessages := func(side string, source *websocket.Conn, destSide string, dest *websocket.Conn) {
		defer copiers.Done()
		buffer := make([]byte, 32*1024)
		failed := false
		report := func(end relayEnd) {
			if !failed {
				failed = true
				done <- end
			}
		}
		noteActivity := func() {
			touch()
			if side == "client" {
				timeline.clientMessage(time.Now())
			} else {
				timeline.appMessage(time.Now())
			}
			hooks.frame(side)
		}
		for {
			kind, reader, err := source.Reader(copyCtx)
			if err != nil {
				report(relayEnd{side: side, err: err})
				return
			}
			if failed {
				if _, err := io.CopyBuffer(io.Discard, reader, buffer); err != nil {
					return
				}
				continue
			}
			if playback != nil && kind == websocket.MessageText {
				data, err := io.ReadAll(reader)
				if err != nil {
					report(relayEnd{side: side, err: err})
					return
				}
				active, err := playback.writeText(copyCtx, dest, side, data)
				if active {
					noteActivity()
				}
				if errors.Is(err, errResidentPlaybackOutput) {
					report(relayEnd{side: side, err: err})
					return
				}
				if err != nil {
					report(relayEnd{side: destSide, err: err, write: true})
				}
				continue
			}
			noteActivity()
			writer, err := dest.Writer(copyCtx, kind)
			if err != nil {
				report(relayEnd{side: destSide, err: err, write: true})
				continue
			}
			_, err = io.CopyBuffer(activityWriter{writer, touch}, reader, buffer)
			closeErr := writer.Close()
			if err != nil {
				// io.CopyBuffer cannot say which side failed; a read limit or source loss
				// surfaces again on the next Reader call, so attribute it to the source.
				report(relayEnd{side: side, err: err})
				return
			}
			if closeErr != nil {
				report(relayEnd{side: destSide, err: closeErr, write: true})
			}
		}
	}
	copiers.Add(2)
	go copyMessages("client", client, "upstream", upstream)
	go copyMessages("upstream", upstream, "client", client)
	reason, end := p.awaitRelayEnd(parent, done, activity, &last, started, lease, hooks)
	if end != nil {
		if end.write {
			// A failed write usually means the destination's own reader just saw its close
			// frame; prefer that report so the code and reason are forwarded faithfully.
			select {
			case second := <-done:
				if websocket.CloseStatus(second.err) != -1 || websocket.CloseStatus(end.err) == -1 {
					end = &second
				}
			case <-time.After(p.cfg.CloseHandshakeTimeout):
			}
		}
		var code websocket.StatusCode
		var text string
		reason, code, text = peerClose(*end)
		if end.side == "upstream" && hooks.upstreamReason(code, text) {
			// An adapter app names its own ending (ADR-151 §8.3), recorded as given.
			reason = text
		}
		if lease.AttachmentEpoch > 0 && parent.Err() == nil && end.side == "client" && !end.write &&
			(errors.Is(end.err, io.EOF) || errors.Is(end.err, net.ErrClosed) || errors.Is(end.err, syscall.ECONNRESET)) {
			reason = appcontrol.ResidentClientLost
		}
		peer := upstream
		if end.side == "upstream" {
			peer = client
		}
		p.closeWithin(stopCopy, closeFrame{peer, code, text})
	} else {
		code := websocket.StatusInternalError
		switch reason {
		case appcontrol.EndedByOrg:
			code = websocket.StatusNormalClosure
		case "idle_timeout", "max_duration", realtime.ReasonInsufficientCredit, realtime.ReasonUnjoined:
			code = websocket.StatusPolicyViolation
		case "gateway_shutdown", realtime.ReasonDrain:
			code = websocket.StatusGoingAway
		case realtime.ReasonBillingUnavailable:
			code = websocket.StatusTryAgainLater
		}
		p.closeWithin(stopCopy, closeFrame{client, code, reason}, closeFrame{upstream, websocket.StatusGoingAway, reason})
	}
	stopCopy()
	_ = client.CloseNow()
	_ = upstream.CloseNow()
	copiers.Wait()
	if playback != nil {
		return reason, &playback.ResidentPlaybackBoundary
	}
	return reason, nil
}

// awaitRelayEnd returns the first direction to end, or the platform reason that ended it.
func (p *AppProxy) awaitRelayEnd(ctx context.Context, done <-chan relayEnd, activity <-chan struct{}, last *atomic.Int64, started time.Time, lease appcontrol.Lease, hooks *relayHooks) (string, *relayEnd) {
	idle := time.NewTimer(lease.IdleTimeout)
	defer idle.Stop()
	idleFired := idle.C
	if hooks.ownsIdle() {
		// A realtime session's idle timer counts client frames only; its hooks enforce it.
		idle.Stop()
		idleFired = nil
	}
	maxDuration := lease.MaxDuration
	if !lease.ResidentExpiresAt.IsZero() {
		maxDuration = min(maxDuration, time.Until(lease.ResidentExpiresAt))
	}
	maximum := time.NewTimer(maxDuration)
	defer maximum.Stop()
	for {
		select {
		case end := <-done:
			return "", &end
		case <-activity:
			if idleFired == nil {
				continue
			}
			if !idle.Stop() {
				select {
				case <-idle.C:
				default:
				}
			}
			idle.Reset(lease.IdleTimeout)
		case reason := <-hooks.ended():
			return reason, nil
		case <-idleFired:
			remaining := lease.IdleTimeout - (time.Since(started) - time.Duration(last.Load()))
			if remaining <= 0 {
				remaining = p.externalIdleRemaining(ctx, lease)
			}
			if remaining > 0 {
				idle.Reset(remaining)
				continue
			}
			return "idle_timeout", nil
		case <-maximum.C:
			return "max_duration", nil
		case <-ctx.Done():
			var ended appcontrol.SessionEnded
			if errors.As(context.Cause(ctx), &ended) {
				return ended.Reason, nil
			}
			return "gateway_shutdown", nil
		}
	}
}

// externalIdleRemaining is the idle time left by activity the authority saw outside the
// WebSocket, or zero. An unavailable report never extends the session.
func (p *AppProxy) externalIdleRemaining(ctx context.Context, lease appcontrol.Lease) time.Duration {
	source, ok := p.cfg.Authority.(AppActivitySource)
	if !ok {
		return 0
	}
	call, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	last, ok := source.LastActivity(call, lease)
	if !ok {
		return 0
	}
	// A relay clock ahead of this one can extend by at most one idle period per check.
	return min(lease.IdleTimeout, lease.IdleTimeout-time.Since(last))
}

// peerClose maps the ending side to the release reason and the close frame for the other
// side: the peer's own code and reason when it sent a close frame, otherwise 1001 to the app
// for a lost client or 1014 to the client for a lost app.
func peerClose(end relayEnd) (string, websocket.StatusCode, string) {
	if errors.Is(end.err, errResidentPlaybackOutput) {
		return appcontrol.ResidentPlaybackInvalid, websocket.StatusBadGateway, appcontrol.ResidentPlaybackInvalid
	}
	code, text := websocket.StatusGoingAway, "client_disconnected"
	if end.side == "upstream" {
		code, text = statusUpstreamUnavailable, "upstream_disconnected"
	}
	status := websocket.CloseStatus(end.err)
	var closeErr websocket.CloseError
	if status != -1 && errors.As(end.err, &closeErr) {
		code, text = closeErr.Code, closeErr.Reason
	}
	if status == websocket.StatusNormalClosure || status == websocket.StatusGoingAway {
		return "closed", code, text
	}
	return end.side + "_disconnected", code, text
}

type closeFrame struct {
	conn   *websocket.Conn
	code   websocket.StatusCode
	reason string
}

// closeWithin sends each close frame and waits a bounded time for the peers to answer. When
// the bound passes, force cancels the copiers' read context, which drops the sockets.
func (p *AppProxy) closeWithin(force context.CancelFunc, frames ...closeFrame) {
	var wg sync.WaitGroup
	for _, frame := range frames {
		reason := frame.reason
		if len(reason) > 123 {
			reason = reason[:123]
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = frame.conn.Close(frame.code, reason)
		}()
	}
	closed := make(chan struct{})
	go func() { wg.Wait(); close(closed) }()
	timer := time.NewTimer(p.cfg.CloseHandshakeTimeout)
	defer timer.Stop()
	select {
	case <-closed:
	case <-timer.C:
		force()
		<-closed
	}
}

// upstreamFailure is why an upstream WebSocket could not be opened, and what the client gets.
type upstreamFailure struct {
	status  int
	message string
	stage   string
	// suspect is the fixed reason when the dial never reached the app; empty otherwise.
	suspect string
	// reason, when set, is the release reason for a failure with its own platform code
	// (a streaming request body that exceeded the bound).
	reason string
	// refusal is the app's own pre-upgrade 402 or 429 answer, which a /v1/realtime test
	// session passes to the client (a simulated outcome, Plan 39 §9a).
	refusal *appRefusal
}

// appRefusal is an app's bounded pre-upgrade refusal.
type appRefusal struct {
	status                  int
	contentType, retryAfter string
	body                    []byte
}

// maxAppRefusalBytes bounds a passed-through refusal body.
const maxAppRefusalBytes = 4 << 10

// appRefused reports a 402 or 429 the app itself answered (never a worker ingress refusal).
func appRefused(response *http.Response) bool {
	return response != nil && response.Header.Get(ingress.RefusalHeader) == "" &&
		(response.StatusCode == http.StatusTooManyRequests || response.StatusCode == http.StatusPaymentRequired)
}

// write answers with the app's refusal, unparsed.
func (a *appRefusal) write(w http.ResponseWriter) {
	if a.contentType != "" {
		w.Header().Set("Content-Type", a.contentType)
	}
	if a.retryAfter != "" {
		w.Header().Set("Retry-After", a.retryAfter)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(a.status)
	_, _ = w.Write(a.body)
}

const (
	// upstreamDialTimeout bounds one upstream dial.
	upstreamDialTimeout = 10 * time.Second
	// minSuspectDial is the shortest dial whose timeout still says something about the
	// replica rather than about a nearly spent handshake deadline.
	minSuspectDial = 2 * time.Second
	// minRerouteBudget is the handshake time a move needs: finding a replica and a dial.
	minRerouteBudget = 3 * time.Second
)

// dialUpstream records possible contact and opens the upstream WebSocket for lease. touched
// becomes true once the authority recorded that the dial may reach the replica.
func (p *AppProxy) dialUpstream(admit context.Context, r *http.Request, handshake appHandshake, lease appcontrol.Lease, touched *bool, setup *sessionSetup) (*websocket.Conn, time.Duration, *upstreamFailure) {
	resuming := lease.AttachmentEpoch > 1
	unavailable := func(stage, message string) *upstreamFailure {
		if resuming {
			return &upstreamFailure{status: http.StatusGone, message: appcontrol.ErrResidentStateLost.Error(), stage: stage}
		}
		return &upstreamFailure{status: http.StatusServiceUnavailable, message: message, stage: stage}
	}
	upstreamURL, err := url.Parse(lease.Endpoint)
	if err != nil || (upstreamURL.Scheme != "http" && upstreamURL.Scheme != "https") {
		return nil, 0, &upstreamFailure{status: http.StatusBadGateway, message: "invalid app endpoint", stage: setupStageEndpoint}
	}
	if upstreamURL.Scheme == "http" {
		upstreamURL.Scheme = "ws"
	} else {
		upstreamURL.Scheme = "wss"
	}
	upstreamURL.RawQuery = withoutPlatformQuery(r.URL.RawQuery)
	// Only the app's own offer travels upstream: no Authorization, cookie or reserved element.
	dialOptions := &websocket.DialOptions{Subprotocols: handshake.offered, HTTPHeader: handshake.upstreamHeaders.Clone()}
	if lease.Ingress != nil {
		// Never fall back to plaintext or to an unverified worker for a bound replica.
		if p.cfg.Ingress == nil || upstreamURL.Scheme != "wss" {
			return nil, 0, &upstreamFailure{status: http.StatusBadGateway, message: "app ingress unavailable", stage: setupStageIngress}
		}
		transport, release := p.ingressTransport(lease.Ingress.Identity)
		defer release()
		dialOptions.HTTPClient = &http.Client{Transport: transport}
		if dialOptions.HTTPHeader == nil {
			dialOptions.HTTPHeader = http.Header{}
		}
		dialOptions.HTTPHeader.Set(ingress.ReplicaHeader, lease.Ingress.Replica)
		dialOptions.HTTPHeader.Set(ingress.GenerationHeader, strconv.FormatInt(lease.Ingress.Generation, 10))
	}
	dialTimeout := upstreamDialTimeout
	if deadline, ok := admit.Deadline(); ok {
		dialTimeout = min(dialTimeout, time.Until(deadline))
	}
	if dialTimeout <= 0 {
		return nil, 0, &upstreamFailure{status: http.StatusBadGateway, message: "app connection unavailable", stage: setupStageDial}
	}
	dialCtx, dialCancel := context.WithTimeout(admit, dialTimeout)
	defer dialCancel()
	setup.resetAttempt()
	if authority, ok := p.cfg.Authority.(AppUpstreamAuthority); ok {
		fenceStart := time.Now()
		if err := authority.BeginUpstream(dialCtx, lease, dialTimeout); err != nil {
			return nil, 0, unavailable(setupStageAuthority, "session authority unavailable")
		}
		setup.record(setupFence, time.Since(fenceStart))
	}
	if trace := setup.trace(); trace != nil {
		dialCtx = httptrace.WithClientTrace(dialCtx, trace)
	}
	*touched = true
	if lease.AttachmentEpoch > 0 {
		resident, ok := p.cfg.Authority.(AppResidentAuthority)
		if !ok || lease.Ingress == nil || resident.StartResident(dialCtx, lease) != nil {
			return nil, 0, unavailable(setupStageAuthority, "resident session unavailable")
		}
		dialOptions.HTTPHeader.Set(appcontrol.ResidentSessionHeader, lease.SessionID)
		dialOptions.HTTPHeader.Set(appcontrol.ResidentEpochHeader, strconv.FormatInt(lease.AttachmentEpoch, 10))
	}
	upstreamStart := time.Now()
	upstream, response, err := websocket.Dial(dialCtx, upstreamURL.String(), dialOptions)
	elapsed := time.Since(upstreamStart)
	if err == nil {
		if response != nil {
			setup.upstreamAnswered(response.Header, lease.Ingress != nil)
		}
		p.warmIngress(lease, true) // the upgrade keeps its connection; have one ready for the next
		return upstream, elapsed, nil
	}
	var refusal *appRefusal
	if handshake.keepRefusal && appRefused(response) {
		refusal = &appRefusal{status: response.StatusCode, contentType: response.Header.Get("Content-Type"), retryAfter: response.Header.Get("Retry-After")}
		if response.Body != nil {
			refusal.body, _ = io.ReadAll(io.LimitReader(response.Body, maxAppRefusalBytes))
		}
	}
	if response != nil && response.Body != nil {
		_ = response.Body.Close()
	}
	failure := &upstreamFailure{status: http.StatusBadGateway, message: "app connection unavailable", stage: setupStageDial, refusal: refusal}
	if resuming {
		failure.status, failure.message = http.StatusGone, appcontrol.ErrResidentStateLost.Error()
	}
	failure.suspect = dialSuspect(dialCtx, admit, lease, response, dialTimeout)
	return nil, elapsed, failure
}

// dialSuspect classifies a failed dial: a fixed suspect reason when it never reached the app,
// or "" when the app answered, the caller gave up, or too little time was left to tell.
func dialSuspect(dialCtx, admit context.Context, lease appcontrol.Lease, response *http.Response, dialTimeout time.Duration) string {
	if response != nil {
		// Only a bound worker ingress can mark a refusal as its own; the app cannot (it strips
		// the header). Without an ingress, any response is the app's own answer.
		if lease.Ingress == nil {
			return ""
		}
		switch response.Header.Get(ingress.RefusalHeader) {
		case ingress.RefusalAppUnavailable:
			return appcontrol.SuspectAppUnavailable
		case ingress.RefusalNotServing:
			return appcontrol.SuspectNotServing
		}
		return ""
	}
	if admit.Err() != nil && !errors.Is(admit.Err(), context.DeadlineExceeded) {
		return "" // the client left, the session ended or the gateway is closing
	}
	if errors.Is(dialCtx.Err(), context.DeadlineExceeded) {
		if dialTimeout < minSuspectDial {
			return ""
		}
		return appcontrol.SuspectTimeout
	}
	return appcontrol.SuspectUnreachable
}

// markSuspect reports the unreachable replica so no gateway admits to it (ADR-093). It is
// bounded and never fails the session itself.
func (p *AppProxy) markSuspect(admit context.Context, lease appcontrol.Lease, reason string) {
	health, ok := p.cfg.Authority.(AppReplicaHealth)
	if !ok {
		return
	}
	call, cancel := context.WithTimeout(context.WithoutCancel(admit), time.Second)
	defer cancel()
	marked, err := health.ReplicaUnreachable(call, lease, reason)
	if err != nil {
		p.cfg.Logger.Warn("suspect replica not recorded", "session", lease.SessionID, "reason", reason, "error", err)
		return
	}
	if marked {
		p.cfg.Metrics.replicaSuspect(reason)
	}
}

// reroute moves a new WebSocket session whose dial never reached the app, once, when enough of
// the handshake deadline remains. Resident sessions, resume, WebRTC signaling, a session the
// directory ended, a departed client and a closing gateway never move.
func (p *AppProxy) reroute(ctx, admit context.Context, route appRoute, lease appcontrol.Lease, failure *upstreamFailure, already bool) (appcontrol.Lease, bool) {
	authority, ok := p.cfg.Authority.(AppRerouteAuthority)
	if !ok || already || failure.suspect == "" || route.kind != routeSessions || lease.AttachmentEpoch != 0 || ctx.Err() != nil {
		return lease, false
	}
	deadline, ok := admit.Deadline()
	if !ok || time.Until(deadline) < minRerouteBudget {
		p.cfg.Metrics.reroute(rerouteNoTime)
		return lease, false
	}
	// Leave the dial its minimum: finding a replica may use only the rest.
	find, cancel := context.WithDeadline(admit, deadline.Add(-minSuspectDial))
	defer cancel()
	next, err := authority.Reroute(find, lease)
	if err != nil {
		outcome := rerouteRefused
		if errors.Is(err, appcontrol.ErrCapacity) || errors.Is(err, context.DeadlineExceeded) {
			outcome = rerouteNoReplica
		}
		p.cfg.Metrics.reroute(outcome)
		if ctx.Err() == nil {
			p.cfg.Logger.Info("session not moved after failed dial", "session", lease.SessionID, "outcome", outcome, "error", err)
		}
		return lease, false
	}
	if next.SessionID != lease.SessionID || next.AttachmentEpoch != 0 {
		p.cfg.Metrics.reroute(rerouteRefused)
		return lease, false
	}
	p.cfg.Metrics.reroute(rerouteMoved)
	return next, true
}

// logAdmissionRefusal records each refused admission, so a refused waiter can be told apart from
// one that waited (CM-03, 2026-11-21: refusals were invisible in gateway logs). A capacity
// refusal carries its code and the retry estimate the client was given.
func (p *AppProxy) logAdmissionRefusal(app, transport string, requested time.Time, err error) {
	attrs := []any{"app", app, "transport", transport, "waited_ms", time.Since(requested).Milliseconds()}
	var refusal *appcontrol.CapacityRefusal
	if errors.As(err, &refusal) {
		attrs = append(attrs, "code", refusal.Code, "retry_after_ms", refusal.RetryAfter.Milliseconds())
		p.cfg.Logger.Info("admission refused for capacity", attrs...)
		return
	}
	p.cfg.Logger.Warn("admission refused", append(attrs, "error", err)...)
}

// addServerTiming answers with the session's setup stages when the gateway is configured to
// (plan 24 A1). Add, not Set: an app's own Server-Timing entries are kept.
func (p *AppProxy) addServerTiming(h http.Header, setup *sessionSetup) {
	if !p.cfg.ServerTiming {
		return
	}
	if value := setup.serverTiming(); value != "" {
		h.Add("Server-Timing", value)
	}
}
