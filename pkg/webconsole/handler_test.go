package webconsole

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func bundle() fstest.MapFS {
	return fstest.MapFS{
		"index.html":            {Data: []byte("<!doctype html><title>console</title>")},
		"favicon.svg":           {Data: []byte("<svg/>")},
		"assets/app-abc123.js":  {Data: []byte("console.info(1)")},
		"assets/app-abc123.css": {Data: []byte("body{}")},
	}
}

func serve(t *testing.T, h http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

func TestConsoleServesFilesAndClientRoutesWithItsPolicy(t *testing.T) {
	api := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	h := WithConsole(bundle(), api)
	cases := []struct {
		target, wantType, wantBody, wantCache string
		status                                int
	}{
		{"/", "text/html", "<!doctype html>", "no-cache", 200},
		{"/orgs/acme/apps", "text/html", "<!doctype html>", "no-cache", 200},
		{"/index.html", "text/html", "<!doctype html>", "no-cache", 200},
		{"/assets/app-abc123.js", "javascript", "console.info", "public, max-age=31536000, immutable", 200},
		{"/assets/app-abc123.css", "text/css", "body{}", "public, max-age=31536000, immutable", 200},
		{"/favicon.svg", "image/svg+xml", "<svg/>", "no-cache", 200},
		// A stale hashed asset must not come back as HTML.
		{"/assets/app-old.js", "", "", "", 404},
		{"/missing.png", "", "", "", 404},
		{"/assets/", "text/html", "<!doctype html>", "no-cache", 200},
	}
	for _, c := range cases {
		rec := serve(t, h, http.MethodGet, c.target)
		if rec.Code != c.status {
			t.Fatalf("%s: status %d, want %d", c.target, rec.Code, c.status)
		}
		for name, want := range SecurityHeaders {
			if got := rec.Header().Get(name); got != want {
				t.Fatalf("%s: %s %q, want %q", c.target, name, got, want)
			}
		}
		if c.status != 200 {
			continue
		}
		if !strings.Contains(rec.Header().Get("Content-Type"), c.wantType) || !strings.HasPrefix(rec.Body.String(), c.wantBody) ||
			rec.Header().Get("Cache-Control") != c.wantCache {
			t.Fatalf("%s: type %q cache %q body %q", c.target, rec.Header().Get("Content-Type"), rec.Header().Get("Cache-Control"), rec.Body.String())
		}
	}
	// The API keeps everything under /v1.
	for _, target := range []string{"/v1/apps", "/v1", "/v1/orgs/x/console"} {
		if rec := serve(t, h, http.MethodGet, target); rec.Code != http.StatusTeapot {
			t.Fatalf("%s did not reach the API: %d", target, rec.Code)
		}
	}
	if rec := serve(t, h, http.MethodPost, "/v1/tenants"); rec.Code != http.StatusTeapot {
		t.Fatalf("API POST: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodPost, "/"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST to the console: %d", rec.Code)
	}
	if rec := serve(t, h, http.MethodHead, "/"); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD: %d %d bytes", rec.Code, rec.Body.Len())
	}
	// Traversal never leaves the bundle.
	for _, target := range []string{"/../go.mod", "/assets/../../etc/passwd", "/%2e%2e/secret"} {
		if rec := serve(t, h, http.MethodGet, target); rec.Code == http.StatusOK && !strings.HasPrefix(rec.Body.String(), "<!doctype html>") {
			t.Fatalf("%s escaped the bundle: %q", target, rec.Body.String())
		}
	}
}

func TestWithoutABundleTheAPIKeepsEveryPath(t *testing.T) {
	api := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	if rec := serve(t, WithConsole(nil, api), http.MethodGet, "/"); rec.Code != http.StatusTeapot {
		t.Fatalf("no bundle: %d", rec.Code)
	}
	// A bundle without index.html is not a console.
	if rec := serve(t, WithConsole(fstest.MapFS{"x.js": {Data: []byte("1")}}, api), http.MethodGet, "/"); rec.Code != http.StatusTeapot {
		t.Fatalf("bundle without index.html: %d", rec.Code)
	}
}
