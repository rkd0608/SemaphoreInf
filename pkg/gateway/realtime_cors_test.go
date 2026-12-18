package gateway

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRealtimeCORSOrigins(t *testing.T) {
	if _, err := ParseRealtimeCORSOrigins("https://console.semafore.dev, http://localhost:5173"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"*", "https://console.semafore.dev/", "console.semafore.dev", "https://a.dev/path", "ftp://a.dev", "https://user@a.dev", "null"} {
		if _, err := ParseRealtimeCORSOrigins(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if got, err := ParseRealtimeCORSOrigins(""); err != nil || got != nil {
		t.Fatalf("empty: %v %v", got, err)
	}
}

func TestRealtimeCORS(t *testing.T) {
	origins, err := ParseRealtimeCORSOrigins("https://console.semafore.dev")
	if err != nil {
		t.Fatal(err)
	}
	reached := 0
	h := realtimeCORS(origins, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached++
		w.WriteHeader(http.StatusCreated)
	}))
	cases := []struct {
		name, method, path, origin string
		status                     int
		allow                      bool
		reaches                    bool
	}{
		{"preflight allowed", http.MethodOptions, "/v1/realtime/client_secrets", "https://console.semafore.dev", 204, true, false},
		{"preflight calls", http.MethodOptions, "/v1/realtime/calls", "https://console.semafore.dev", 204, true, false},
		{"preflight other origin", http.MethodOptions, "/v1/realtime/client_secrets", "https://evil.example", 204, false, false},
		{"post allowed", http.MethodPost, "/v1/realtime/client_secrets", "https://console.semafore.dev", 201, true, true},
		{"post other origin", http.MethodPost, "/v1/realtime/client_secrets", "https://evil.example", 201, false, true},
		{"socket path untouched", http.MethodGet, "/v1/realtime", "https://console.semafore.dev", 201, false, true},
		{"no origin", http.MethodPost, "/v1/realtime/client_secrets", "", 201, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			before := reached
			req := httptest.NewRequest(c.method, c.path, nil)
			if c.origin != "" {
				req.Header.Set("Origin", c.origin)
			}
			req.Header.Set("Access-Control-Request-Method", "POST")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			got := rec.Header().Get("Access-Control-Allow-Origin")
			if rec.Code != c.status || (got == c.origin && c.origin != "") != c.allow || (reached > before) != c.reaches {
				t.Fatalf("%d allow=%q reached=%v", rec.Code, got, reached > before)
			}
			if c.allow && rec.Header().Get("Access-Control-Allow-Credentials") != "" {
				t.Fatal("credentials allowed")
			}
			if c.path != "/v1/realtime" && rec.Header().Values("Vary") == nil {
				t.Fatal("no Vary: Origin")
			}
		})
	}
	// Without origins the handler is returned unchanged.
	inner := http.NotFoundHandler()
	if h := realtimeCORS(nil, inner); h == nil {
		t.Fatal("nil handler")
	}
}
