package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// AppWebRTCAuthority admits WebRTC sessions and lets a gateway claim one with its attach
// ticket (CORE-03c). Media never passes through the gateway; only app signaling does.
type AppWebRTCAuthority interface {
	CreateWebRTCSession(ctx context.Context, grant, app string) (appcontrol.WebRTCSession, error)
	AttachWebRTC(ctx context.Context, ticket, app, sessionID string) (appcontrol.Lease, error)
}

type appWebRTCResumeAuthority interface {
	ResumeWebRTC(ctx context.Context, app, sessionID, grant string) (appcontrol.WebRTCSession, error)
}

type routeKind int

const (
	routeSessions routeKind = iota
	routeWebRTCCreate
	routeWebRTCSignaling
	routeResidentResume
	routeWebRTCResume
	routeStream
)

type appRoute struct {
	kind         routeKind
	app, session string
}

// maxWebRTCCreateBody bounds the optional JSON object a client may send to the create route.
const maxWebRTCCreateBody = 1024

// parseAppRoute recognizes /v1/apps/{app}/sessions, /v1/apps/{app}/webrtc-sessions,
// /v1/apps/{app}/webrtc-sessions/{session}/signaling and /stream with a 32-hex session ID.
// /v1/apps/{app}/stream[/anything] is the HTTP-streaming request route (CORE-03f); the
// suffix is the app's own path and is never parsed here.
func parseAppRoute(path string) (appRoute, bool) {
	rest, ok := strings.CutPrefix(path, "/v1/apps/")
	if !ok {
		return appRoute{}, false
	}
	parts := strings.Split(rest, "/")
	if parts[0] == "" {
		return appRoute{}, false
	}
	switch {
	case len(parts) == 2 && parts[1] == "sessions":
		return appRoute{kind: routeSessions, app: parts[0]}, true
	case len(parts) == 2 && parts[1] == "webrtc-sessions":
		return appRoute{kind: routeWebRTCCreate, app: parts[0]}, true
	case len(parts) == 4 && parts[1] == "webrtc-sessions" && parts[3] == "signaling" && appcontrol.ValidSessionID(parts[2]):
		return appRoute{kind: routeWebRTCSignaling, app: parts[0], session: parts[2]}, true
	case len(parts) == 4 && parts[1] == "webrtc-sessions" && parts[3] == "resume" && appcontrol.ValidSessionID(parts[2]):
		return appRoute{kind: routeWebRTCResume, app: parts[0], session: parts[2]}, true
	case len(parts) == 4 && parts[1] == "sessions" && parts[3] == "resume" && appcontrol.ValidSessionID(parts[2]):
		return appRoute{kind: routeResidentResume, app: parts[0], session: parts[2]}, true
	case len(parts) >= 2 && parts[1] == "stream":
		return appRoute{kind: routeStream, app: parts[0]}, true
	}
	return appRoute{}, false
}

func signalingPath(app, session string) string {
	return "/v1/apps/" + url.PathEscape(app) + "/webrtc-sessions/" + session + "/signaling"
}

type webrtcSessionResponse struct {
	SessionID       string                      `json:"session_id"`
	SignalingURL    string                      `json:"signaling_url"`
	AttachTicket    string                      `json:"attach_ticket"`
	AttachExpiresAt time.Time                   `json:"attach_expires_at"`
	ICE             appcontrol.ICEConfiguration `json:"ice_configuration"`
	MaxDurationS    int                         `json:"max_duration_s"`
	ResumeGrant     string                      `json:"resume_grant,omitempty"`
}

// serveWebRTCCreate redeems a session grant (bearer header only) for a WebRTC app. Every
// check runs before the grant is redeemed. The response carries a bearer credential, so it
// is never cached.
func (p *AppProxy) serveWebRTCAdmission(ctx context.Context, w http.ResponseWriter, r *http.Request, route appRoute) {
	transport := transportWebRTCCreate
	credentialPrefix := appcontrol.SessionGrantPrefix
	if route.kind == routeWebRTCResume {
		transport, credentialPrefix = transportWebRTCResume, appcontrol.ResumeGrantPrefix
	}
	if r.Method == http.MethodOptions {
		p.webrtcPreflight(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST, OPTIONS")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := validateOrigin(r, p.allowed, false); err != nil {
		p.cfg.Metrics.refusedRequest(transport, err.status)
		http.Error(w, err.reason, err.status)
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		p.cfg.Metrics.refusedRequest(transport, http.StatusBadRequest)
		http.Error(w, "query not accepted", http.StatusBadRequest)
		return
	}
	grant, refused := bearerCredential(r.Header.Values("Authorization"))
	if refused == nil && !strings.HasPrefix(grant, credentialPrefix) {
		refused = refuse(http.StatusUnauthorized, "session grant required")
	}
	if refused != nil {
		p.cfg.Metrics.refusedRequest(transport, refused.status)
		http.Error(w, refused.reason, refused.status)
		return
	}
	if status, reason := readEmptyObject(r.Body); status != 0 {
		p.cfg.Metrics.refusedRequest(transport, status)
		http.Error(w, reason, status)
		return
	}
	// Admission waits only while capacity is coming, bounded by the client's own request and
	// any operator admission timeout (ADR-090), as on the WebSocket route.
	admit, done := context.WithCancel(ctx)
	if p.cfg.AdmissionTimeout > 0 {
		admit, done = context.WithTimeout(ctx, p.cfg.AdmissionTimeout)
	}
	defer done()
	requested := p.cfg.Metrics.startAdmission()
	var session appcontrol.WebRTCSession
	var err error
	if route.kind == routeWebRTCResume {
		resume, ok := p.cfg.WebRTC.(appWebRTCResumeAuthority)
		if !ok {
			err = appcontrol.ErrUnsupportedProtocol
		} else {
			session, err = resume.ResumeWebRTC(admit, route.app, route.session, grant)
		}
	} else {
		session, err = p.cfg.WebRTC.CreateWebRTCSession(admit, grant, route.app)
	}
	p.cfg.Metrics.admitted(transport, err, requested)
	if err != nil {
		p.cfg.Logger.Warn("webrtc admission refused", "app", route.app, "error", err)
		writeAdmissionError(w, err, publicAdmissionError(err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Semaphore-Session-ID", session.SessionID)
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(webrtcSessionResponse{
		SessionID: session.SessionID, SignalingURL: signalingPath(route.app, session.SessionID),
		AttachTicket: session.AttachTicket, AttachExpiresAt: session.AttachExpiresAt.UTC(),
		ICE: session.ICE, MaxDurationS: max(1, int(session.MaxDuration/time.Second)), ResumeGrant: session.ResumeGrant,
	})
}

// readEmptyObject accepts no body or an empty JSON object; the route takes no parameters yet.
func readEmptyObject(body io.Reader) (int, string) {
	data, err := io.ReadAll(io.LimitReader(body, maxWebRTCCreateBody+1))
	if err != nil {
		return http.StatusBadRequest, "unreadable body"
	}
	if len(data) > maxWebRTCCreateBody {
		return http.StatusRequestEntityTooLarge, "body too large"
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return 0, ""
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var empty struct{}
	if decoder.Decode(&empty) != nil || decoder.More() {
		return http.StatusBadRequest, "body must be an empty JSON object"
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return http.StatusBadRequest, "body must be an empty JSON object"
	}
	return 0, ""
}

// publicAdmissionError names only platform outcomes, never internal error detail.
func publicAdmissionError(err error) string {
	for _, known := range []error{
		appcontrol.ErrSessionGrant, appcontrol.ErrSessionQuota, appcontrol.ErrQueueFull, appcontrol.ErrOverloaded, appcontrol.ErrUnknownApp,
		appcontrol.ErrWrongTransport, appcontrol.ErrUnsupportedProtocol, appcontrol.ErrRelayUnavailable,
		appcontrol.ErrAppPaused, appcontrol.ErrAppSuspended, appcontrol.ErrCapacity,
		appcontrol.ErrResidentNotDetached, appcontrol.ErrResidentStateLost,
	} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return "app authority unavailable"
}

// webrtcPreflight answers a browser CORS preflight for the create route. Only the gateway's
// own origin and configured origins pass, and credentialed (cookie) requests are never allowed.
func (p *AppProxy) webrtcPreflight(w http.ResponseWriter, r *http.Request) {
	if err := validateOrigin(r, p.allowed, true); err != nil {
		http.Error(w, err.reason, err.status)
		return
	}
	if r.Header.Get("Access-Control-Request-Method") != http.MethodPost {
		w.Header().Set("Allow", "POST, OPTIONS")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
	h.Set("Access-Control-Allow-Methods", http.MethodPost)
	h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
	h.Set("Access-Control-Max-Age", "600")
	h.Set("Vary", "Origin")
	w.WriteHeader(http.StatusNoContent)
}
