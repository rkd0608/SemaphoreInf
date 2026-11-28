package ingress

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The ingress reports its own serving-check time; an app cannot forge it (plan 24 A1).
func TestWorkerIngressReportsItsServingCheckTime(t *testing.T) {
	authority, caPEM, _, err := GenerateAuthority(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(CheckTimeHeader, "1") // a forged value the ingress must replace
		_, _ = w.Write([]byte("ok"))
	}))
	defer app.Close()
	_, portText, _ := net.SplitHostPort(strings.TrimPrefix(app.URL, "http://"))
	port, _ := strconv.Atoi(portText)
	const checkDelay = 20 * time.Millisecond
	worker, err := NewWorker(port, func(context.Context, string, int64) error {
		time.Sleep(checkDelay)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	identity := WorkerIdentity("alloc-1", 1)
	csr, err := worker.NewCSR()
	if err != nil {
		t.Fatal(err)
	}
	cert, err := authority.IssueWorker(csr, identity, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Install(identity, cert, authority.CA()); err != nil {
		t.Fatal(err)
	}
	listener, err := tls.Listen("tcp", "127.0.0.1:0", worker.TLSConfig())
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: worker, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	defer func() { _ = server.Close() }()

	gw := gatewayCredential(t, authority, caPEM)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: gw.TLSConfig(identity)}, Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+listener.Addr().String()+"/", nil)
	req.Header = http.Header{ReplicaHeader: {"replica-1"}, GenerationHeader: {"1"}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if got := resp.Header.Values(CheckTimeHeader); len(got) != 1 {
		t.Fatalf("want exactly one check-time header, got %v", got)
	}
	checked, ok := CheckTime(resp.Header)
	if !ok || checked < checkDelay || checked > 5*time.Second {
		t.Fatalf("check time %v (ok=%v), want at least %v and not the app's forged value", checked, ok, checkDelay)
	}
}

func TestCheckTimeRefusesInvalidValues(t *testing.T) {
	for _, value := range []string{"", "x", "-1", "60000001", "1.5"} {
		if _, ok := CheckTime(http.Header{CheckTimeHeader: {value}}); ok {
			t.Fatalf("accepted check time %q", value)
		}
	}
	if d, ok := CheckTime(http.Header{CheckTimeHeader: {"12500"}}); !ok || d != 12500*time.Microsecond {
		t.Fatalf("CheckTime(12500) = %v, %v", d, ok)
	}
}
