package gateway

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
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/ingress"
)

// ingressAuthority binds every lease to one worker ingress identity.
type ingressAuthority struct {
	*testAppAuthority
	identity string
}

func (a *ingressAuthority) Acquire(ctx context.Context, tenant, app string) (appcontrol.Lease, error) {
	lease, err := a.testAppAuthority.Acquire(ctx, tenant, app)
	lease.Ingress = &appcontrol.IngressTarget{Identity: a.identity, Replica: "replica-1", Generation: 1}
	return lease, err
}

// Plan 24 A3: consecutive WebSocket sessions to one worker reuse a pooled, warmed mutual TLS
// connection instead of dialing and handshaking each time, and the gateway's own metric says so.
func TestConsecutiveSessionsReuseAWarmedIngressConnection(t *testing.T) {
	authority, caPEM, _, err := ingress.GenerateAuthority(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		kind, data, err := c.Read(r.Context())
		if err == nil {
			_ = c.Write(r.Context(), kind, data)
		}
	}))
	t.Cleanup(backend.Close)
	_, portText, _ := net.SplitHostPort(strings.TrimPrefix(backend.URL, "http://"))
	port, _ := strconv.Atoi(portText)
	var checks atomic.Int64
	worker, err := ingress.NewWorker(port, func(context.Context, string, int64) error {
		checks.Add(1)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	identity := ingress.WorkerIdentity("alloc-a3", 1)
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
	ingressServer := &http.Server{Handler: worker, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = ingressServer.Serve(listener) }()
	t.Cleanup(func() { _ = ingressServer.Close() })

	client := gatewayIngressClient(t, authority, caPEM)
	a := &ingressAuthority{
		testAppAuthority: &testAppAuthority{endpoint: "https://" + listener.Addr().String(), idle: 5 * time.Second, max: 30 * time.Second},
		identity:         identity,
	}
	reg := prometheus.NewRegistry()
	metrics, err := NewAppMetrics(reg)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := NewAppProxy(AppProxyConfig{
		Authority:       a,
		Ingress:         client,
		Policies:        []AppPolicy{{TenantID: "tenant", Token: strings.Repeat("s", 32), Apps: []string{"echo"}}},
		MaxMessageBytes: 4 << 20,
		Metrics:         metrics,
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(proxy)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = proxy.Close(ctx)
		server.Close()
	})

	session := func(i int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/apps/echo/sessions",
			&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + strings.Repeat("s", 32)}}})
		if err != nil {
			t.Fatalf("session %d: %v", i, err)
		}
		defer func() { _ = c.CloseNow() }()
		if err := c.Write(ctx, websocket.MessageText, []byte("hi")); err != nil {
			t.Fatal(err)
		}
		if _, data, err := c.Read(ctx); err != nil || string(data) != "hi" {
			t.Fatalf("session %d echo: %q %v", i, data, err)
		}
		_ = c.Close(websocket.StatusNormalClosure, "")
	}
	reused := func() float64 {
		families, err := reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range families {
			if f.GetName() == "semaphore_gateway_upstream_connections_total" {
				for _, m := range f.GetMetric() {
					labels := map[string]string{}
					for _, l := range m.GetLabel() {
						labels[l.GetName()] = l.GetValue()
					}
					if labels["transport"] == transportWebSocket && labels["connection"] == "reused" {
						return m.GetCounter().GetValue()
					}
				}
			}
		}
		return 0
	}

	session(1) // cold: dials, and warms one upgrade-class connection for the next session
	if got := testutil.ToFloat64(mustCounter(t, reg, transportWebSocket, "new")); got != 1 {
		t.Fatalf("first session new connections: %v, want 1", got)
	}
	for i := 2; i <= 4; i++ {
		deadline := time.Now().Add(5 * time.Second)
		for client.Warming(identity) && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		session(i)
	}
	if got := reused(); got != 3 {
		t.Fatalf("sessions 2-4 reused %v pooled connections, want 3", got)
	}
	if got := checks.Load(); got != 4 {
		t.Fatalf("ingress ran %d serving checks for 4 sessions; every session must be checked", got)
	}
}

func gatewayIngressClient(t *testing.T, a *ingress.Authority, caPEM []byte) *ingress.GatewayClient {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := a.IssueGateway(&key.PublicKey, time.Hour)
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
	t.Cleanup(client.Close)
	return client
}
