package gateway

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/ingress"
)

// CORE-03f: one admitted streaming HTTP request, pinned to one replica by the same grants,
// slots, generations and limits as a WebSocket session. The request's method, path, query and
// body and the response's status, headers and bytes pass through opaquely — no SSE, JSON,
// token or model parsing — after the platform's own credentials and hop-by-hop headers are
// stripped. Usage runs from the moment the request is sent to the replica to stream end, and is
// committed only once the app answered with a first byte (or an empty completed answer), so a
// failed dial stays free. A client that disconnects ends the session and frees the slot exactly
// once. Until 2026-12-17 the clock started at the first response byte, which billed only the
// body transfer of a non-streaming answer (Plan 39 B1, about 60x under).

// streamMethods are the client methods proxied to the app; platform control verbs are not.
var streamMethods = []string{
	http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete,
}

// streamStrippedHeaders never reach the app: the platform credential, browser credentials,
// hop-by-hop framing and the platform's own knobs. Everything else is the customer's.
var streamStrippedHeaders = []string{
	"Authorization",
	"Cookie",
	"Connection",
	"Keep-Alive",
	"Proxy-Authenticate",
	"Proxy-Authorization",
	"Te",
	"Trailer",
	"Transfer-Encoding",
	"Upgrade",
	"Host",
	"Content-Length",
	maxWaitHeader,
}

func isStrippedStreamHeader(name string) bool {
	canonical := http.CanonicalHeaderKey(name)
	if strings.HasPrefix(canonical, "X-Semaphore-") {
		return true
	}
	return slices.Contains(streamStrippedHeaders, canonical)
}

// streamHandshake is a validated streaming request: exactly one credential, an acceptable
// origin and a bounded admission wait. Browsers can set headers on plain HTTP, so the
// subprotocol carrier does not exist here and no platform element is ever proxied.
type streamHandshake struct {
	grant   string // session grant from the bearer header
	key     string // API key from the bearer header
	maxWait time.Duration
}

// parseStreamHandshake validates the request before any credential is redeemed or any slot
// is reserved.
func parseStreamHandshake(r *http.Request, allowed map[string]bool) (streamHandshake, *handshakeError) {
	bearer, err := bearerCredential(r.Header.Values("Authorization"))
	if err != nil {
		return streamHandshake{}, err
	}
	if bearer == "" {
		return streamHandshake{}, refuse(http.StatusUnauthorized, "credential required")
	}
	if strings.HasPrefix(bearer, appcontrol.AttachTicketPrefix) {
		return streamHandshake{}, refuse(http.StatusBadRequest, "attach tickets are for WebRTC sessions")
	}
	if err := validateOrigin(r, allowed, false); err != nil {
		return streamHandshake{}, err
	}
	h := streamHandshake{}
	if strings.HasPrefix(bearer, appcontrol.SessionGrantPrefix) {
		h.grant = bearer
	} else {
		h.key = bearer
	}
	if err := validateQuery(r.URL.RawQuery, bearer); err != nil {
		return streamHandshake{}, err
	}
	if h.maxWait, err = clientMaxWait(r); err != nil {
		return streamHandshake{}, err
	}
	return h, nil
}

// streamPrefix is the platform's own route; everything after it is the app's path, opaquely.
// App names are plain [a-z0-9-], so the client's spelling needs no unescaping.
func streamPrefix(app string) string {
	return "/v1/apps/" + app + "/stream"
}

// serveStream admits one streaming request and relays it to the pinned replica. A request
// that fails before the app answers is not rerouted: its body has left the client and cannot
// be replayed, so the failure is reported honestly and the replica is marked suspect when the
// request never reached the app (ADR-093).
func (p *AppProxy) serveStream(ctx context.Context, w http.ResponseWriter, r *http.Request, route appRoute) {
	transport := transportHTTPStream
	if r.Method == http.MethodOptions {
		p.streamPreflight(w, r)
		return
	}
	if validateOrigin(r, p.allowed, false) == nil {
		p.streamCORS(w, r)
	}
	if !slices.Contains(streamMethods, r.Method) {
		w.Header().Set("Allow", strings.Join(append([]string{http.MethodOptions}, streamMethods...), ", "))
		p.cfg.Metrics.refusedRequest(transport, http.StatusMethodNotAllowed)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// A declared request larger than the bound never reserves a slot.
	if r.ContentLength > p.cfg.MaxMessageBytes {
		p.cfg.Metrics.refusedRequest(transport, http.StatusRequestEntityTooLarge)
		http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
		return
	}
	handshake, refused := parseStreamHandshake(r, p.allowed)
	if refused != nil {
		p.cfg.Metrics.refusedRequest(transport, refused.status)
		http.Error(w, refused.reason, refused.status)
		return
	}
	if !strings.HasPrefix(r.URL.EscapedPath(), streamPrefix(route.app)) {
		http.Error(w, "invalid app path", http.StatusBadRequest)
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
	lease, err := p.admitStream(waiting, route, handshake)
	setup := newSessionSetup(requested)
	setup.record(setupAdmission, time.Since(requested))
	setup.recordAdmissionTrace(admissionTrace)
	p.cfg.Metrics.admitted(transport, err, requested)
	if errors.Is(err, errUnauthorized) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if err != nil {
		p.logAdmissionRefusal(route.app, transport, requested, err)
		writeAdmissionError(w, err, err.Error())
		return
	}
	if watcher, ok := p.cfg.Authority.(AppSessionWatcher); ok {
		var stopWatch context.CancelFunc
		ctx, stopWatch = watcher.Watch(ctx, lease)
		defer stopWatch()
	}
	// Setup bounds upload/dial/headers, while the request context must remain live
	// for the response body. Stop the cancellation bridge before ending setup.
	admit, admitDone := context.WithTimeout(ctx, p.cfg.HandshakeTimeout)
	defer admitDone()
	upstream, upstreamDone := context.WithCancel(ctx)
	defer upstreamDone()
	stopSetup := context.AfterFunc(admit, upstreamDone)
	defer stopSetup()
	touched := false
	reason := "handshake_failed"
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
		}
	}()
	// Transport cancellation alone cannot interrupt a Read of the incoming request
	// body. Bound that socket too, including an upload still in flight when the app
	// answers early. Join the cancellation callback before clearing its deadline.
	if r.Body != nil && r.Body != http.NoBody {
		input := http.NewResponseController(w)
		deadline, _ := admit.Deadline()
		if err := input.SetReadDeadline(deadline); err != nil {
			http.Error(w, "app connection unavailable", http.StatusBadGateway)
			return
		}
		readStopped := make(chan struct{})
		stopRead := context.AfterFunc(upstream, func() {
			defer close(readStopped)
			_ = input.SetReadDeadline(time.Now())
		})
		defer func() {
			upstreamDone()
			if !stopRead() {
				<-readStopped
			}
			_ = input.SetReadDeadline(time.Time{})
		}()
	}
	response, elapsed, failure := p.sendUpstream(admit, upstream, w, r, route, lease, &touched, setup)
	// elapsed is measured from the moment the request left for the replica.
	dispatched := time.Now().Add(-elapsed)
	if !stopSetup() {
		upstreamDone()
		if failure == nil {
			_ = response.Body.Close()
			failure = &upstreamFailure{status: http.StatusBadGateway, message: "app connection unavailable", stage: setupStageDial}
		}
	}
	admitDone()
	if failure != nil {
		if failure.suspect != "" && ctx.Err() == nil {
			p.markSuspect(admit, lease, failure.suspect)
		}
		p.cfg.Metrics.setupFailed(failure.stage)
		if failure.reason != "" {
			reason = failure.reason
		}
		http.Error(w, failure.message, failure.status)
		return
	}
	defer func() { _ = response.Body.Close() }()
	p.cfg.Metrics.upgradedUpstream(transport, lease.Ingress != nil, elapsed)
	setup.upstreamAnswered(response.Header, lease.Ingress != nil)
	p.cfg.Metrics.setupDone(transport, setup)
	timeline = p.cfg.Metrics.sessionStarted()
	timeline.clientMessage(time.Now())
	// The upstream's status and headers are the app's own answer, forwarded opaquely; the
	// platform's namespace is overwritten before anything is sent.
	header := w.Header()
	for name, values := range response.Header {
		if !strings.HasPrefix(http.CanonicalHeaderKey(name), "X-Semaphore-") {
			header[name] = values
		}
	}
	if values := withoutPlatformServerTiming(header.Values("Server-Timing")); len(values) > 0 {
		header["Server-Timing"] = values
	} else {
		header.Del("Server-Timing")
	}
	header.Set("X-Semaphore-Session-ID", lease.SessionID)
	header.Set("Cache-Control", "no-store")
	p.streamCORS(w, r)
	p.addServerTiming(header, setup)
	w.WriteHeader(response.StatusCode)
	reason = p.streamBody(ctx, w, response.Body, lease, dispatched, timeline, upstreamDone)
	p.cfg.Metrics.sessionEnded(reason, timeline)
}

// admitStream reserves a slot with the one credential the streaming route accepts: a session
// grant or an API key, never an attach ticket.
func (p *AppProxy) admitStream(ctx context.Context, route appRoute, h streamHandshake) (appcontrol.Lease, error) {
	switch {
	case h.grant != "":
		if p.cfg.GrantAuthority == nil {
			return appcontrol.Lease{}, errUnauthorized
		}
		return p.cfg.GrantAuthority.AcquireGrant(ctx, h.grant, route.app)
	case h.key != "":
		tenant := p.legacyTenant(ctx, h.key, route.app)
		if tenant == "" {
			return appcontrol.Lease{}, errUnauthorized
		}
		return p.cfg.Authority.Acquire(ctx, tenant, route.app)
	}
	return appcontrol.Lease{}, errUnauthorized
}

// sendUpstream sends the client's request to the pinned replica: same method, path and query,
// the customer's headers minus the stripped set, and a request body bounded by the proxy's
// message bound.
func (p *AppProxy) sendUpstream(admit, upstream context.Context, w http.ResponseWriter, r *http.Request, route appRoute, lease appcontrol.Lease, touched *bool, setup *sessionSetup) (*http.Response, time.Duration, *upstreamFailure) {
	unavailable := func(stage, message string) *upstreamFailure {
		return &upstreamFailure{status: http.StatusServiceUnavailable, message: message, stage: stage}
	}
	upstreamURL, err := url.Parse(lease.Endpoint)
	if err != nil || (upstreamURL.Scheme != "http" && upstreamURL.Scheme != "https") {
		return nil, 0, &upstreamFailure{status: http.StatusBadGateway, message: "invalid app endpoint", stage: setupStageEndpoint}
	}
	// The route prefix is the platform's own; everything after /stream is the app's path.
	suffix, _ := strings.CutPrefix(r.URL.Path, streamPrefix(route.app))
	escaped, _ := strings.CutPrefix(r.URL.EscapedPath(), streamPrefix(route.app))
	if suffix == "" {
		suffix, escaped = "/", "/"
	}
	upstreamURL.Path, upstreamURL.RawPath, upstreamURL.RawQuery = suffix, escaped, withoutPlatformQuery(r.URL.RawQuery)
	requestCtx := upstream
	if trace := setup.trace(); trace != nil {
		requestCtx = httptrace.WithClientTrace(upstream, trace)
	}
	request, err := http.NewRequestWithContext(requestCtx, r.Method, upstreamURL.String(), nil)
	if err != nil {
		return nil, 0, &upstreamFailure{status: http.StatusBadGateway, message: "invalid app endpoint", stage: setupStageEndpoint}
	}
	for name, values := range r.Header {
		if !isStrippedStreamHeader(name) {
			request.Header[name] = values
		}
	}
	// The body copy may exceed the bound only when the client did not declare its length;
	// the transport then fails the upload and the client is told, not the app blamed.
	request.Body = http.MaxBytesReader(w, r.Body, p.cfg.MaxMessageBytes)
	// Let the transport frame known-length requests using the parsed length,
	// never the raw client header. Unknown-length streams stay unbuffered.
	request.ContentLength = r.ContentLength
	transport := &http.Transport{}
	release := transport.CloseIdleConnections
	if lease.Ingress != nil {
		// Never fall back to plaintext or to an unverified worker for a bound replica.
		if p.cfg.Ingress == nil || upstreamURL.Scheme != "https" {
			return nil, 0, &upstreamFailure{status: http.StatusBadGateway, message: "app ingress unavailable", stage: setupStageIngress}
		}
		transport, release = p.ingressTransport(lease.Ingress.Identity)
		request.Header[ingress.ReplicaHeader] = []string{lease.Ingress.Replica}
		request.Header[ingress.GenerationHeader] = []string{strconv.FormatInt(lease.Ingress.Generation, 10)}
	}
	defer release()
	if authority, ok := p.cfg.Authority.(AppUpstreamAuthority); ok {
		fenceStart := time.Now()
		if err := authority.BeginUpstream(admit, lease, p.cfg.HandshakeTimeout); err != nil {
			return nil, 0, unavailable(setupStageAuthority, "session authority unavailable")
		}
		setup.record(setupFence, time.Since(fenceStart))
	}
	*touched = true
	upstreamStart := time.Now()
	response, err := transport.RoundTrip(request)
	elapsed := time.Since(upstreamStart)
	if err != nil {
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, elapsed, &upstreamFailure{
				status: http.StatusRequestEntityTooLarge, message: "request too large",
				stage: setupStageDial, reason: "request_too_large",
			}
		}
		failure := &upstreamFailure{status: http.StatusBadGateway, message: "app connection unavailable", stage: setupStageDial}
		failure.suspect = dialSuspect(admit, admit, lease, response, p.cfg.HandshakeTimeout)
		return nil, elapsed, failure
	}
	if response.Body == nil {
		return nil, elapsed, &upstreamFailure{status: http.StatusBadGateway, message: "app connection unavailable", stage: setupStageDial}
	}
	p.warmIngress(lease, false) // the stream holds its connection until it ends
	return response, elapsed, nil
}

// streamRead is one upstream read: the bytes that arrived, and the read's outcome.
type streamRead struct {
	data []byte
	err  error
}

// connectedAtFirstByte commits the usage clock once a byte reached the client, starting it at
// dispatched, when the request was sent to the replica: a non-streaming app does all its work
// before its first byte, and that work holds the replica (Plan 39 B1). An authority without
// AppDispatchAuthority falls back to starting the clock now. Off the relay path, it also records
// first-output timing (ADR-107) without parsing anything.
func (p *AppProxy) connectedAtFirstByte(lease appcontrol.Lease, dispatched time.Time, timeline *relayTimeline) bool {
	ctx, done := context.WithTimeout(context.Background(), p.cfg.CleanupTimeout)
	defer done()
	connect := func() error { return p.cfg.Authority.Connected(ctx, lease) }
	if since, ok := p.cfg.Authority.(AppDispatchAuthority); ok {
		connect = func() error { return since.ConnectedSince(ctx, lease, dispatched) }
	}
	if err := connect(); err != nil {
		p.cfg.Metrics.setupFailed(setupStageConnectedCommit)
		return false
	}
	timeline.appMessage(time.Now())
	return true
}

// streamBody relays the response bytes to the client until the stream ends, a bound ends it
// or the client leaves. Only this goroutine writes to the client, so nothing touches the
// response after the handler returns; the reader goroutine only reads the upstream body,
// which closing aborts. Memory is bounded by one read buffer and one chunk copy; a slow
// reader applies backpressure through the channel instead of growing a queue.
func readAppStream(ctx context.Context, body io.Reader) (<-chan streamRead, <-chan struct{}) {
	reads := make(chan streamRead, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		buffer := make([]byte, 32*1024)
		for {
			n, err := body.Read(buffer)
			var data []byte
			if n > 0 {
				data = make([]byte, n)
				copy(data, buffer[:n])
			}
			select {
			case reads <- streamRead{data: data, err: err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	return reads, finished
}

func (p *AppProxy) streamBody(ctx context.Context, w http.ResponseWriter, body io.ReadCloser, lease appcontrol.Lease, dispatched time.Time, timeline *relayTimeline, cancelUpstream context.CancelFunc) string {
	reading, stopReads := context.WithCancel(ctx)
	reads, finished := readAppStream(reading, body)
	defer func() {
		stopReads()
		cancelUpstream()
		_ = body.Close()
		<-finished
	}()
	output := http.NewResponseController(w)
	writeStopped := make(chan struct{})
	stopWrite := context.AfterFunc(ctx, func() {
		defer close(writeStopped)
		_ = output.SetWriteDeadline(time.Now())
	})
	defer func() {
		if !stopWrite() {
			<-writeStopped
		}
		_ = output.SetWriteDeadline(time.Time{})
	}()
	maximumAt := time.Now().Add(lease.MaxDuration)
	idleAt := time.Now().Add(lease.IdleTimeout)
	idle := time.NewTimer(lease.IdleTimeout)
	defer idle.Stop()
	maximum := time.NewTimer(lease.MaxDuration)
	defer maximum.Stop()
	// parentEnd names the ending the parent context imposed on the stream: an ended session's
	// own reason, a gateway shutdown, or the request's client leaving.
	parentEnd := func() string {
		var ended appcontrol.SessionEnded
		if errors.As(context.Cause(ctx), &ended) {
			return ended.Reason
		}
		if p.ctx.Err() != nil {
			return "gateway_shutdown"
		}
		return "client_disconnected"
	}
	writeEnd := func(err error, deadline time.Time) string {
		var timedOut net.Error
		if errors.As(err, &timedOut) && timedOut.Timeout() {
			// Socket deadlines may fire just before the matching Go timer.
			if deadline.Equal(maximumAt) {
				return "max_duration"
			}
			if deadline.Equal(idleAt) {
				return "idle_timeout"
			}
		}
		switch {
		case ctx.Err() != nil:
			return parentEnd()
		case !time.Now().Before(maximumAt):
			return "max_duration"
		case !time.Now().Before(idleAt):
			return "idle_timeout"
		default:
			return "client_disconnected"
		}
	}
	firstByte := true
	// deliver writes one read's bytes to the client and reports the ending it implies; ""
	// means the stream continues.
	deliver := func(r streamRead) string {
		if len(r.data) > 0 {
			deadline := time.Now().Add(10 * time.Second)
			if maximumAt.Before(deadline) {
				deadline = maximumAt
			}
			if idleAt.Before(deadline) {
				deadline = idleAt
			}
			if err := output.SetWriteDeadline(deadline); err != nil {
				return writeEnd(err, deadline)
			}
			if ctx.Err() != nil {
				return parentEnd()
			}
			if _, werr := w.Write(r.data); werr != nil {
				return writeEnd(werr, deadline)
			}
			if err := output.Flush(); err != nil {
				return writeEnd(err, deadline)
			}
			if firstByte {
				if !p.connectedAtFirstByte(lease, dispatched, timeline) {
					return "handshake_failed"
				}
				firstByte = false
			}
			if !idle.Stop() {
				select {
				case <-idle.C:
				default:
				}
			}
			idle.Reset(lease.IdleTimeout)
			idleAt = time.Now().Add(lease.IdleTimeout)
		}
		switch {
		case r.err == nil:
			return ""
		case errors.Is(r.err, io.EOF):
			if firstByte {
				// An empty completed answer is a real answer: settle it with zero stream time.
				if !p.connectedAtFirstByte(lease, dispatched, timeline) {
					return "handshake_failed"
				}
				firstByte = false
			}
			return "closed"
		case ctx.Err() != nil:
			// The upstream error echoes the parent's own ending; the parent is the cause.
			return parentEnd()
		case firstByte:
			// The app was reached and answered nothing.
			return "handshake_failed"
		}
		return "upstream_disconnected"
	}
	for {
		select {
		case r := <-reads:
			if reason := deliver(r); reason != "" {
				return reason
			}
		case <-idle.C:
			// Closing the body aborts a stalled upstream read; the reader then reports once.
			_ = body.Close()
			return "idle_timeout"
		case <-maximum.C:
			_ = body.Close()
			return "max_duration"
		case <-ctx.Done():
			return parentEnd()
		}
	}
}

func (p *AppProxy) streamCORS(w http.ResponseWriter, r *http.Request) {
	if origin := r.Header.Get("Origin"); origin != "" {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		if !headerHasToken(w.Header().Values("Vary"), "Origin") {
			w.Header().Add("Vary", "Origin")
		}
		w.Header().Set("Access-Control-Expose-Headers", "X-Semaphore-Session-ID, Server-Timing, Retry-After")
	}
}

// streamPreflight answers a browser's CORS preflight for the streaming route.
func (p *AppProxy) streamPreflight(w http.ResponseWriter, r *http.Request) {
	if err := validateOrigin(r, p.allowed, true); err != nil {
		http.Error(w, err.reason, err.status)
		return
	}
	if !slices.Contains(streamMethods, r.Header.Get("Access-Control-Request-Method")) {
		w.Header().Set("Allow", strings.Join(append([]string{http.MethodOptions}, streamMethods...), ", "))
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
	h.Set("Access-Control-Allow-Methods", strings.Join(streamMethods, ", "))
	h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, "+maxWaitHeader)
	h.Set("Access-Control-Max-Age", "600")
	h.Set("Vary", "Origin")
	w.WriteHeader(http.StatusNoContent)
}
