package turnrelay

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// MinControlTokenBytes is the shortest accepted control token.
const MinControlTokenBytes = 32

// AssignRequest asks the relay for one session's scoped relay.
type AssignRequest struct {
	Session string    `json:"session_id"`
	Peer    string    `json:"peer"`
	Expires time.Time `json:"expires_at"`
}

// AssignResponse returns the session's relay-only ICE configuration.
type AssignResponse struct {
	Session string                      `json:"session_id"`
	ICE     appcontrol.ICEConfiguration `json:"ice_configuration"`
	Expires time.Time                   `json:"expires_at"`
}

// ControlHandler serves the private control API gateways use: POST /v1/relays,
// GET and DELETE /v1/relays/{session}. It must listen only on the control network.
func ControlHandler(r *Relay, token string) (http.Handler, error) {
	if len(token) < MinControlTokenBytes {
		return nil, errors.New("turnrelay: control token too short")
	}
	want := sha256.Sum256([]byte(token))
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/relays", func(w http.ResponseWriter, req *http.Request) {
		var body AssignRequest
		decoder := json.NewDecoder(io.LimitReader(req.Body, 4096))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&body) != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		peer, err := netip.ParseAddrPort(body.Peer)
		if err != nil {
			http.Error(w, "invalid peer", http.StatusBadRequest)
			return
		}
		a, err := r.Assign(Grant{Session: body.Session, Peer: peer, Expires: body.Expires})
		switch {
		case errors.Is(err, ErrInvalidGrant):
			http.Error(w, err.Error(), http.StatusBadRequest)
		case errors.Is(err, ErrExists):
			http.Error(w, err.Error(), http.StatusConflict)
		case errors.Is(err, ErrNoPorts), errors.Is(err, ErrClosed):
			w.Header().Set("Retry-After", "1")
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
		case err != nil:
			http.Error(w, "relay unavailable", http.StatusInternalServerError)
		default:
			writeJSON(w, http.StatusCreated, AssignResponse{Session: a.Session, ICE: a.ICE, Expires: a.Expires.UTC()})
		}
	})
	mux.HandleFunc("GET /v1/relays/{session}", func(w http.ResponseWriter, req *http.Request) {
		stats, ok := r.Stats(req.PathValue("session"))
		if !ok {
			http.NotFound(w, req)
			return
		}
		writeJSON(w, http.StatusOK, stats)
	})
	mux.HandleFunc("DELETE /v1/relays/{session}", func(w http.ResponseWriter, req *http.Request) {
		if !validSession(req.PathValue("session")) {
			http.NotFound(w, req)
			return
		}
		if err := r.Revoke(req.PathValue("session")); err != nil {
			http.Error(w, "revocation unconfirmed", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		given, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
		got := sha256.Sum256([]byte(given))
		if !ok || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, req)
	}), nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
