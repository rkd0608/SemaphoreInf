// Package webconsole serves the built web console on the API's origin (ADR-096).
package webconsole

import (
	"bytes"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

// SecurityHeaders are set on every console response. They are the policy the local Caddy edge
// applied to the console (Plan 19), now defined once.
var SecurityHeaders = map[string]string{
	"Content-Security-Policy": "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'",
	"X-Content-Type-Options":  "nosniff",
	"Referrer-Policy":         "no-referrer",
	"X-Frame-Options":         "DENY",
}

const (
	apiPrefix      = "/v1"
	immutableCache = "public, max-age=31536000, immutable"
	revalidate     = "no-cache"
)

// WithConsole sends /v1 and everything under it to api, and every other path to the console
// bundle. With no bundle, or one without index.html, api keeps every path.
func WithConsole(bundle fs.FS, api http.Handler) http.Handler {
	if bundle == nil {
		return api
	}
	if _, err := fs.Stat(bundle, "index.html"); err != nil {
		return api
	}
	console := handler{bundle: bundle}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == apiPrefix || strings.HasPrefix(r.URL.Path, apiPrefix+"/") {
			api.ServeHTTP(w, r)
			return
		}
		console.ServeHTTP(w, r)
	})
}

type handler struct{ bundle fs.FS }

func (h handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	for name, value := range SecurityHeaders {
		w.Header().Set(name, value)
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "" {
		name = "index.html"
	}
	if h.serveFile(w, r, name) {
		return
	}
	// Client-side routes have no extension; a missing file with one is a real 404, so a stale
	// hashed asset never comes back as HTML.
	if path.Ext(name) != "" {
		http.NotFound(w, r)
		return
	}
	if !h.serveFile(w, r, "index.html") {
		http.NotFound(w, r)
	}
}

// serveFile serves one regular file of the bundle, reporting false if there is none.
func (h handler) serveFile(w http.ResponseWriter, r *http.Request, name string) bool {
	if !fs.ValidPath(name) {
		return false
	}
	data, err := fs.ReadFile(h.bundle, name)
	if err != nil {
		return false // missing, or a directory
	}
	if strings.HasPrefix(name, "assets/") {
		w.Header().Set("Cache-Control", immutableCache)
	} else {
		w.Header().Set("Cache-Control", revalidate)
	}
	http.ServeContent(w, r, name, time.Time{}, io.ReadSeeker(bytes.NewReader(data)))
	return true
}
