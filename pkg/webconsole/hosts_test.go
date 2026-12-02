package webconsole

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSplitHostsKeepsBrowserSessionsOnTheConsoleHost(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	h, err := SplitHosts(next, "https://api.semafore.app", "https://console.semafore.app")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, host, target, location string
		status                       int
	}{
		{"API call on the API host", "api.semafore.app", "/v1/orgs", "", http.StatusTeapot},
		{"CLI device grant on the API host", "api.semafore.app", "/v1/auth/cli/device", "", http.StatusTeapot},
		{"console page on the API host", "api.semafore.app", "/orgs/acme?tab=apps", "https://console.semafore.app/orgs/acme?tab=apps", http.StatusPermanentRedirect},
		{"root on the API host", "API.semafore.app", "/", "https://console.semafore.app/", http.StatusPermanentRedirect},
		{"browser sign-in on the API host", "api.semafore.app", "/v1/auth/login?return=%2F", "https://console.semafore.app/v1/auth/login?return=%2F", http.StatusPermanentRedirect},
		{"sign-in callback on the API host", "api.semafore.app", "/v1/auth/callback?code=x", "https://console.semafore.app/v1/auth/callback?code=x", http.StatusPermanentRedirect},
		{"console host is untouched", "console.semafore.app", "/v1/auth/login", "", http.StatusTeapot},
		{"internal name is untouched", "10.0.1.5:8443", "/orgs", "", http.StatusTeapot},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, tt.target, nil)
			r.Host = tt.host
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if rec.Code != tt.status || rec.Header().Get("Location") != tt.location {
				t.Fatalf("got %d %q, want %d %q", rec.Code, rec.Header().Get("Location"), tt.status, tt.location)
			}
		})
	}
}

func TestSplitHostsRefusesBadOrigins(t *testing.T) {
	next := http.NotFoundHandler()
	for _, pair := range [][2]string{
		{"https://api.semafore.app", "https://api.semafore.app"},
		{"http://api.semafore.app", "https://console.semafore.app"},
		{"https://api.semafore.app/", "https://console.semafore.app"},
		{"https://api.semafore.app", ""},
	} {
		if _, err := SplitHosts(next, pair[0], pair[1]); err == nil {
			t.Errorf("SplitHosts(%q, %q) accepted", pair[0], pair[1])
		}
	}
}
