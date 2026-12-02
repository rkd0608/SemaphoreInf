package webconsole

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// Browser-only API routes: they start or finish a cookie session, which must live on the
// console's host.
var browserRoutes = map[string]bool{
	"/v1/auth/login":    true,
	"/v1/auth/callback": true,
}

// SplitHosts serves the console and the API from one process under two public hosts. On the
// API host, console pages and browser sign-in redirect to the console host (308), so the
// session cookie is only ever set there; everything else under /v1 is served. Other hosts,
// such as the console host or an internal balancer name, see the handler unchanged.
func SplitHosts(next http.Handler, apiOrigin, consoleOrigin string) (http.Handler, error) {
	api, err := originHost(apiOrigin)
	if err != nil {
		return nil, err
	}
	console, err := originHost(consoleOrigin)
	if err != nil {
		return nil, err
	}
	if api == console {
		return nil, errors.New("webconsole: API and console origins must differ")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Host, api) || isAPIPath(r.URL.Path) && !browserRoutes[r.URL.Path] {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, consoleOrigin+r.URL.RequestURI(), http.StatusPermanentRedirect)
	}), nil
}

func isAPIPath(p string) bool { return p == apiPrefix || strings.HasPrefix(p, apiPrefix+"/") }

func originHost(origin string) (string, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Host == "" || origin != "https://"+u.Host {
		return "", errors.New("webconsole: origins must be exact https origins")
	}
	return strings.ToLower(u.Host), nil
}
