package gateway

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/realtime"
)

const (
	// maxSDPBytes bounds an SDP offer and the app's answer (ADR-151 §10).
	maxSDPBytes = 64 << 10
)

// serveCalls is POST /v1/realtime/calls?model=: one request admits with a bearer grant, dials
// the app's signaling WebSocket with the claims, sends the SDP offer as one text frame and
// answers 201 with the app's first frame. Neither is parsed. The signaling socket then stays
// open for the session's life; its close ends the session (ADR-151 §10).
func (rp *RealtimeProxy) serveCalls(w http.ResponseWriter, r *http.Request) {
	p := rp.proxy
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
		p.webrtcPreflight(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST, OPTIONS")
		rp.writeError(w, &realtime.Error{Status: http.StatusMethodNotAllowed, Code: "method_not_allowed", Message: "use POST"})
		return
	}
	if p.cfg.WebRTC == nil {
		rp.writeError(w, errRealtimeNotFound)
		return
	}
	done, closed := p.enter()
	if closed != "" {
		rp.writeError(w, realtime.ErrOverloaded.With(closed, ""))
		return
	}
	defer done()
	if refused := validateOrigin(r, p.allowed, false); refused != nil {
		rp.writeError(w, &realtime.Error{Status: refused.status, Code: "origin_not_allowed", Message: refused.reason})
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Expose-Headers", "Location")
		w.Header().Set("Vary", "Origin")
	}
	if media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || media != "application/sdp" {
		rp.writeError(w, realtime.ErrInvalidValue.With("the body must be an application/sdp offer", "body"))
		return
	}
	grant, refused := bearerCredential(r.Header.Values("Authorization"))
	if refused != nil || !validGrantToken(grant) {
		rp.writeError(w, realtime.ErrInvalidGrant.With("a client secret (sg_...) is required as the bearer credential", ""))
		return
	}
	offer, err := io.ReadAll(io.LimitReader(r.Body, maxSDPBytes+1))
	if err != nil || len(offer) == 0 || len(offer) > maxSDPBytes {
		rp.writeError(w, realtime.ErrInvalidValue.With("the SDP offer must be 1 byte to 64 KiB", "body"))
		return
	}
	maxWait, waitRefused := clientMaxWait(r)
	if waitRefused != nil {
		rp.writeError(w, realtime.ErrInvalidValue.With(waitRefused.reason, maxWaitQuery))
		return
	}
	ctx := r.Context()
	caller, ref, terms, err := rp.realtimeCaller(ctx, r, "", grant)
	if caller.OrgID != "" {
		setKeyMode(w, caller.Test)
	}
	if err != nil {
		rp.writeError(w, err)
		return
	}
	res, err := rp.resolve(ctx, ref, caller, terms)
	if err != nil {
		rp.writeError(w, err)
		return
	}
	if err := rp.allowSession(ctx, caller, grant); err != nil {
		rp.writeError(w, err)
		return
	}
	slot, maxWait, err := rp.gateAdmission(ctx, r, caller, res, terms, maxWait)
	if err != nil {
		rp.writeError(w, err)
		return
	}
	defer slot.releaseUnlessKept()
	waiting, stopWaiting := rp.admissionContext(ctx, maxWait)
	defer stopWaiting()
	requested := p.cfg.Metrics.startAdmission()
	served := rp.payingWait(caller, res.App)
	lease, err := rp.admitCall(waiting, grant, res.App)
	served()
	p.cfg.Metrics.admitted(transportWebRTCCreate, err, requested)
	if err != nil {
		p.logAdmissionRefusal(res.App, transportWebRTCCreate, requested, err)
		rp.writeError(w, rp.admissionRefusal(err, caller, res))
		return
	}
	session, err := rp.newSession(ctx, &lease, res, caller, terms, realtime.TransportWebRTC)
	if err != nil {
		rp.refuseAdmitted(lease, session)
		rp.writeError(w, err)
		return
	}
	session.slot = slot
	rp.runCall(ctx, w, lease, session, offer, requested)
}

// admitCall redeems the grant for a WebRTC session and claims it at once: the two steps of the
// native create and signaling routes in one.
func (rp *RealtimeProxy) admitCall(ctx context.Context, grant, app string) (appcontrol.Lease, error) {
	created, err := rp.proxy.cfg.WebRTC.CreateWebRTCSession(ctx, grant, app)
	if err != nil {
		return appcontrol.Lease{}, err
	}
	return rp.proxy.cfg.WebRTC.AttachWebRTC(ctx, created.AttachTicket, app, created.SessionID)
}

// runCall dials signaling, exchanges the offer for the answer, and keeps the socket for the
// session in the background. Every path releases the lease exactly once.
func (rp *RealtimeProxy) runCall(ctx context.Context, w http.ResponseWriter, lease appcontrol.Lease, s *realtimeSession, offer []byte, requested time.Time) {
	p := rp.proxy
	admit, admitDone := context.WithTimeout(ctx, p.cfg.HandshakeTimeout)
	defer admitDone()
	touched := false
	reason := "handshake_failed"
	background := false
	release := func() {
		cleanup, done := context.WithTimeout(context.Background(), p.cfg.CleanupTimeout)
		defer done()
		if err := p.cfg.Authority.Release(cleanup, lease, reason, touched); err != nil {
			p.cfg.Metrics.unconfirmedRelease()
			rp.cfg.Logger.Error("realtime call release unconfirmed", "session", lease.SessionID, "error", err)
			return
		}
		s.settle(cleanup)
	}
	defer func() {
		if !background {
			release()
		}
	}()
	setup := newSessionSetup(requested)
	// The signaling dial forwards no query to the app.
	signaling := (&http.Request{URL: &url.URL{}}).WithContext(admit)
	handshake := appHandshake{upstreamHeaders: s.upstreamHeaders(), keepRefusal: s.test}
	upstream, _, failure := p.dialUpstream(admit, signaling, handshake, lease, &touched, setup)
	if failure != nil && s.test && failure.refusal != nil {
		failure.refusal.write(w)
		return
	}
	if failure != nil {
		rp.writeError(w, &realtime.Error{Status: failure.status, Code: "upstream_unavailable", Message: failure.message, RetryAfter: time.Second})
		return
	}
	upstream.SetReadLimit(maxSDPBytes)
	if err := p.cfg.Authority.Connected(admit, lease); err != nil {
		_ = upstream.Close(websocket.StatusInternalError, "session authority unavailable")
		rp.writeError(w, errRealtimeUnavailable)
		return
	}
	answer, err := exchangeOffer(admit, upstream, offer)
	if err != nil {
		reason = "upstream_disconnected"
		_ = upstream.CloseNow()
		rp.writeError(w, &realtime.Error{Status: http.StatusBadGateway, Code: "upstream_unavailable", Message: "the model did not answer the offer"})
		return
	}
	upstream.SetReadLimit(p.cfg.MaxMessageBytes)
	// The session is the background's from here: tracked by the proxy, released there.
	finished, stop := p.enter()
	if stop != "" {
		reason = "gateway_shutdown"
		_ = upstream.Close(websocket.StatusGoingAway, reason)
		rp.writeError(w, realtime.ErrOverloaded.With(stop, ""))
		return
	}
	background = true
	sessionCtx := context.WithoutCancel(ctx)
	hooks := s.begin(sessionCtx, lease)
	s.billingStarted(time.Now())
	w.Header().Set("Content-Type", "application/sdp")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Location", "/v1/realtime/calls/"+lease.SessionID)
	w.Header().Set("X-Semaphore-Session-ID", lease.SessionID)
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write(answer)
	go func() {
		defer finished()
		defer release()
		defer s.stop()
		reason = rp.holdSignaling(sessionCtx, upstream, lease, hooks)
		_ = upstream.CloseNow()
	}()
}

// exchangeOffer sends the offer as one text frame and returns the app's first frame, opaque.
func exchangeOffer(ctx context.Context, upstream *websocket.Conn, offer []byte) ([]byte, error) {
	if err := upstream.Write(ctx, websocket.MessageText, offer); err != nil {
		return nil, err
	}
	_, answer, err := upstream.Read(ctx)
	if err != nil {
		return nil, err
	}
	if len(answer) == 0 {
		return nil, errors.New("empty answer")
	}
	return answer, nil
}

// holdSignaling keeps the signaling socket until the app closes it or a platform bound ends
// the session. Later app frames are read and discarded unopened: with /calls there is no
// client socket to relay them to.
func (rp *RealtimeProxy) holdSignaling(ctx context.Context, upstream *websocket.Conn, lease appcontrol.Lease, hooks *relayHooks) string {
	p := rp.proxy
	sessionCtx := ctx
	if watcher, ok := p.cfg.Authority.(AppSessionWatcher); ok {
		var stopWatch context.CancelFunc
		sessionCtx, stopWatch = watcher.Watch(ctx, lease)
		defer stopWatch()
	}
	closed := make(chan error, 1)
	activity := make(chan struct{}, 1)
	go func() {
		for {
			_, reader, err := upstream.Reader(context.WithoutCancel(ctx))
			if err != nil {
				closed <- err
				return
			}
			select {
			case activity <- struct{}{}:
			default:
			}
			if _, err := io.Copy(io.Discard, reader); err != nil {
				closed <- err
				return
			}
		}
	}()
	idle := time.NewTimer(lease.IdleTimeout)
	defer idle.Stop()
	maximum := time.NewTimer(lease.MaxDuration)
	defer maximum.Stop()
	closeWith := func(code websocket.StatusCode, reason string) string {
		_ = upstream.Close(code, reason)
		return reason
	}
	for {
		select {
		case err := <-closed:
			var closeErr websocket.CloseError
			if errors.As(err, &closeErr) {
				if hooks.upstreamReason(closeErr.Code, closeErr.Reason) {
					return closeErr.Reason
				}
				if closeErr.Code == websocket.StatusNormalClosure || closeErr.Code == websocket.StatusGoingAway {
					return "closed"
				}
			}
			return "upstream_disconnected"
		case <-activity:
			idle.Reset(lease.IdleTimeout)
		case <-idle.C:
			if remaining := p.externalIdleRemaining(sessionCtx, lease); remaining > 0 {
				idle.Reset(remaining)
				continue
			}
			return closeWith(websocket.StatusPolicyViolation, "idle_timeout")
		case <-maximum.C:
			return closeWith(websocket.StatusPolicyViolation, "max_duration")
		case reason := <-hooks.ended():
			code := websocket.StatusPolicyViolation
			if reason == realtime.ReasonDrain {
				code = websocket.StatusGoingAway
			}
			return closeWith(code, reason)
		case <-p.ctx.Done():
			return closeWith(websocket.StatusGoingAway, "gateway_shutdown")
		case <-sessionCtx.Done():
			var ended appcontrol.SessionEnded
			if errors.As(context.Cause(sessionCtx), &ended) {
				return closeWith(websocket.StatusNormalClosure, ended.Reason)
			}
			return closeWith(websocket.StatusGoingAway, "gateway_shutdown")
		}
	}
}
