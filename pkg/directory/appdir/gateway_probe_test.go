package appdir

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/ingress"
)

// probeFixture is a fixture app behind a real worker ingress, reachable only over mutual TLS.
func probeFixture(t *testing.T, reply func([]byte) (websocket.MessageType, []byte, bool), healthy bool) (string, *ingress.GatewayClient, string) {
	t.Helper()
	return ingressFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			if !healthy {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		case "/echo":
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			kind, out, send := reply(data)
			if !send {
				<-r.Context().Done()
				return
			}
			_ = conn.Write(r.Context(), kind, out)
			_, _, _ = conn.Read(r.Context())
		default:
			http.NotFound(w, r)
		}
	}))
}

func ingressFixture(t *testing.T, appHandler http.Handler) (string, *ingress.GatewayClient, string) {
	t.Helper()
	app := httptest.NewServer(appHandler)
	t.Cleanup(app.Close)
	_, portText, _ := net.SplitHostPort(strings.TrimPrefix(app.URL, "http://"))
	port, _ := strconv.Atoi(portText)
	return ingressForPort(t, port)
}

func ingressForPort(t *testing.T, port int) (string, *ingress.GatewayClient, string) {
	t.Helper()
	workers, client := ingressForPorts(t, port)
	return workers[0].endpoint, client, workers[0].identity
}

type testWorkerIngress struct{ endpoint, identity string }

func ingressForPorts(t *testing.T, ports ...int) ([]testWorkerIngress, *ingress.GatewayClient) {
	t.Helper()
	authority, caPEM, _, err := ingress.GenerateAuthority(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var targets []testWorkerIngress
	for i, port := range ports {
		worker, err := ingress.NewWorker(port, func(context.Context, string, int64) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		identity := ingress.WorkerIdentity("alloc-probe-"+strconv.Itoa(i), 1)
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
		t.Cleanup(func() { _ = server.Close() })
		targets = append(targets, testWorkerIngress{"https://" + listener.Addr().String() + "/echo", identity})
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := authority.IssueGateway(&key.PublicKey, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	client, err := ingress.NewGatewayClient(caPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))
	if err != nil {
		t.Fatal(err)
	}
	return targets, client
}

func TestGatewayProbesHealthAndNativeExchangeThroughIngress(t *testing.T) {
	spec := appspec.Spec{
		Path: "/echo", Health: appspec.Health{Path: "/health"},
		Probe: &appspec.NativeProbe{Send: []byte("probe-in"), Expect: []byte("probe-"), TimeoutS: 2},
	}
	echo := func(data []byte) (websocket.MessageType, []byte, bool) { return websocket.MessageBinary, data, true }
	run := func(reply func([]byte) (websocket.MessageType, []byte, bool), healthy bool, identity func(string) string) (string, string) {
		t.Helper()
		endpoint, client, id := probeFixture(t, reply, healthy)
		g := &Gateway{cfg: GatewayConfig{Ingress: client}}
		target := ingressProbeTarget{replica: "r1", endpoint: endpoint, identity: identity(id), spec: spec, generation: 3, epoch: 1}
		health := g.probeOne(t.Context(), target)
		if health != "" {
			return health, ""
		}
		return health, g.probeNative(t.Context(), target)
	}
	same := func(id string) string { return id }
	if health, native := run(echo, true, same); health != "" || native != "" {
		t.Fatalf("healthy echo: %q %q", health, native)
	}
	if health, _ := run(echo, false, same); health != "unhealthy_status" {
		t.Fatalf("unhealthy app: %q", health)
	}
	if health, _ := run(echo, true, func(string) string { return ingress.WorkerIdentity("alloc-probe", 2) }); health != "unreachable" {
		t.Fatalf("wrong identity: %q", health)
	}
	cases := map[string]struct {
		reply func([]byte) (websocket.MessageType, []byte, bool)
		want  string
	}{
		"mismatch": {func([]byte) (websocket.MessageType, []byte, bool) {
			return websocket.MessageBinary, []byte("other"), true
		}, "native_probe_mismatch"},
		"wrong type":    {func(d []byte) (websocket.MessageType, []byte, bool) { return websocket.MessageText, d, true }, "native_probe_mismatch"},
		"never replies": {func([]byte) (websocket.MessageType, []byte, bool) { return 0, nil, false }, "native_probe_timeout"},
	}
	for name, c := range cases {
		if health, native := run(c.reply, true, same); health != "" || native != c.want {
			t.Fatalf("%s: %q %q", name, health, native)
		}
	}
}
