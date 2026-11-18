package ingress

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
)

// ingressRequest is a gateway request as it reaches ServeHTTP after mutual TLS.
func ingressRequest() *http.Request {
	r := httptest.NewRequest(http.MethodGet, "https://worker/echo", nil)
	r.TLS = &tls.ConnectionState{}
	r.Header.Set(ReplicaHeader, "r1")
	r.Header.Set(GenerationHeader, "3")
	return r
}

func appPort(t *testing.T, h http.Handler) int {
	t.Helper()
	app := httptest.NewServer(h)
	t.Cleanup(app.Close)
	u, err := url.Parse(app.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func TestWorkerMarksOnlyItsOwnRefusals(t *testing.T) {
	serving := func(context.Context, string, int64) error { return nil }
	// The app's own answer passes through without any header in the platform namespace.
	port := appPort(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(RefusalHeader, RefusalAppUnavailable)
		w.Header().Set("X-Semaphore-Session-ID", "forged")
		w.Header().Set("X-App", "kept")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	worker, err := NewWorker(port, serving)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	worker.ServeHTTP(rec, ingressRequest())
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get(RefusalHeader) != "" || rec.Header().Get("X-Semaphore-Session-ID") != "" || rec.Header().Get("X-App") != "kept" {
		t.Fatalf("app answer: %d %v", rec.Code, rec.Header())
	}

	// The app is down: the ingress refuses and says so.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	down, err := NewWorker(dead, serving)
	if err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	down.ServeHTTP(rec, ingressRequest())
	if rec.Code != http.StatusBadGateway || rec.Header().Get(RefusalHeader) != RefusalAppUnavailable {
		t.Fatalf("app down: %d %v", rec.Code, rec.Header())
	}

	// The generation is not serving here: refused without reaching the app.
	stale, err := NewWorker(port, func(context.Context, string, int64) error { return errors.New("recycled") })
	if err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	stale.ServeHTTP(rec, ingressRequest())
	if rec.Code != http.StatusConflict || rec.Header().Get(RefusalHeader) != RefusalNotServing {
		t.Fatalf("not serving: %d %v", rec.Code, rec.Header())
	}

	// A malformed binding is a gateway fault, not the replica's: no refusal mark.
	bad := ingressRequest()
	bad.Header.Del(ReplicaHeader)
	rec = httptest.NewRecorder()
	worker.ServeHTTP(rec, bad)
	if rec.Code != http.StatusBadRequest || rec.Header().Get(RefusalHeader) != "" {
		t.Fatalf("bad binding: %d %v", rec.Code, rec.Header())
	}
}
