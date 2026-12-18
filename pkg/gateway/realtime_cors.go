package gateway

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/semaphoreinf/platform/pkg/realtime"
)

// Browser access to the realtime front door's HTTP routes (Plan 39 R5b): the console mints
// test client secrets at /v1/realtime/client_secrets with a svc_test_ key and posts SDP to
// /v1/realtime/calls. When the console is served from another origin than the gateway, those
// routes answer CORS for the configured console origins only (SEMA_REALTIME_CORS_ORIGINS).
// Credentials are never allowed: the browser sends a Bearer key or grant, never cookies.
// The WebSocket route needs no CORS. With no origins configured nothing changes.

// corsPaths are the front door's routes a browser calls with fetch.
var corsPaths = map[string]bool{
	"/v1/realtime/client_secrets":        true,
	"/v1/realtime/client_secrets/revoke": true,
	"/v1/realtime/calls":                 true,
}

// ParseRealtimeCORSOrigins reads a comma-separated list of exact origins (scheme://host[:port]).
// Wildcards, paths and anything but http or https are refused.
func ParseRealtimeCORSOrigins(raw string) (map[string]bool, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	out := map[string]bool{}
	for _, item := range strings.Split(raw, ",") {
		origin := strings.TrimSpace(item)
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil ||
			u.Path != "" || u.RawQuery != "" || u.Fragment != "" || strings.Contains(u.Host, "*") ||
			u.Scheme+"://"+u.Host != origin {
			return nil, fmt.Errorf("realtime CORS origin %q must be scheme://host[:port]", origin)
		}
		out[origin] = true
	}
	if len(out) == 0 {
		return nil, errors.New("realtime CORS origins are empty")
	}
	return out, nil
}

// realtimeCORS wraps next with CORS for origins on corsPaths. A preflight is answered here;
// a request from another origin gets no CORS headers, so the browser refuses its response.
func realtimeCORS(origins map[string]bool, next http.Handler) http.Handler {
	if len(origins) == 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !corsPaths[r.URL.Path] {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Add("Vary", "Origin")
		origin := r.Header.Get("Origin")
		allowed := origin != "" && origins[origin]
		if allowed {
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Access-Control-Expose-Headers", "Location, Retry-After, "+realtime.KeyModeHeader)
		}
		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			if allowed {
				h := w.Header()
				h.Set("Access-Control-Allow-Methods", "POST")
				h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
				h.Set("Access-Control-Max-Age", "600")
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}
