package gateway

import (
	"bytes"
	"context"
	"encoding/hex"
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

type routeKind int

const (
	routeSessions routeKind = iota
	routeWebRTCCreate
	routeWebRTCSignaling
)

type appRoute struct {
	kind         routeKind
	app, session string
}

// maxWebRTCCreateBody bounds the optional JSON object a client may send to the create route.
const maxWebRTCCreateBody = 1024

// parseAppRoute recognizes /v1/apps/{app}/sessions, /v1/apps/{app}/webrtc-sessions and
// /v1/apps/{app}/webrtc-sessions/{session}/signaling with a 32-hex session ID.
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
	case len(parts) == 4 && parts[1] == "webrtc-sessions" && parts[3] == "signaling" && validSessionID(parts[2]):
		return appRoute{kind: routeWebRTCSignaling, app: parts[0], session: parts[2]}, true
	}
	return appRoute{}, false
}

func validSessionID(id string) bool {
	_, err := hex.DecodeString(id)
	return len(id) == 32 && err == nil && strings.ToLower(id) == id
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
}

// serveWebRTCCreate redeems a session grant (bearer header only) for a WebRTC app. Every
// check runs before the grant is redeemed. The response carries a bearer credential, so it
// is never cached.
func (p *AppProxy) serveWebRTCCreate(ctx context.Context, w http.ResponseWriter, r *http.Request, app string) {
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
		p.cfg.Metrics.refusedRequest(transportWebRTCCreate, err.status)
		http.Error(w, err.reason, err.status)
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		p.cfg.Metrics.refusedRequest(transportWebRTCCreate, http.StatusBadRequest)
		http.Error(w, "query not accepted", http.StatusBadRequest)
		return
	}
	grant, refused := bearerCredential(r.Header.Values("Authorization"))
	if refused == nil && !strings.HasPrefix(grant, appcontrol.SessionGrantPrefix) {
		refused = refuse(http.StatusUnauthorized, "session grant required")
	}
	if refused != nil {
		p.cfg.Metrics.refusedRequest(transportWebRTCCreate, refused.status)
		http.Error(w, refused.reason, refused.status)
		return
	}
	if status, reason := readEmptyObject(r.Body); status != 0 {
		p.cfg.Metrics.refusedRequest(transportWebRTCCreate, status)
		http.Error(w, reason, status)
		return
	}
	admit, done := context.WithTimeout(ctx, p.cfg.HandshakeTimeout)
	defer done()
	requested := p.cfg.Metrics.startAdmission()
	session, err := p.cfg.WebRTC.CreateWebRTCSession(admit, grant, app)
	p.cfg.Metrics.admitted(transportWebRTCCreate, err, requested)
	if err != nil {
		p.cfg.Logger.Warn("webrtc admission refused", "app", app, "error", err)
		writeAdmissionError(w, err, publicAdmissionError(err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Semaphore-Session-ID", session.SessionID)
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(webrtcSessionResponse{
		SessionID: session.SessionID, SignalingURL: signalingPath(app, session.SessionID),
		AttachTicket: session.AttachTicket, AttachExpiresAt: session.AttachExpiresAt.UTC(),
		ICE: session.ICE, MaxDurationS: int(session.MaxDuration / time.Second),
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
		appcontrol.ErrSessionGrant, appcontrol.ErrSessionQuota, appcontrol.ErrQueueFull, appcontrol.ErrUnknownApp,
		appcontrol.ErrWrongTransport, appcontrol.ErrUnsupportedProtocol, appcontrol.ErrRelayUnavailable,
		appcontrol.ErrAppPaused, appcontrol.ErrAppSuspended, appcontrol.ErrCapacity,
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
