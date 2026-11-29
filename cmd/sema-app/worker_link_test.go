package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/ingress"
)

type liveEpochs map[string]int64

func (l liveEpochs) PreparedWorkerEpochLive(_ context.Context, allocation string, epoch int64) error {
	if l[allocation] != epoch {
		return errors.New("not live")
	}
	return nil
}

func TestWorkerPathConfigValidation(t *testing.T) {
	for _, tc := range []struct {
		cfg workerPathConfig
		ok  bool
	}{
		{workerPathConfig{mode: "dial"}, true},
		{workerPathConfig{mode: "link", listen: "127.0.0.1:18444"}, true},
		{workerPathConfig{mode: "link"}, false},
		{workerPathConfig{mode: "dial", listen: ":18444"}, false},
		{workerPathConfig{mode: "link", listen: "nonsense"}, false},
		{workerPathConfig{mode: "tunnel"}, false},
	} {
		if err := tc.cfg.validate(); (err == nil) != tc.ok {
			t.Errorf("%+v: %v", tc.cfg, err)
		}
	}
	if got := splitGateways(" a:1, ,b:2,"); len(got) != 2 || got[0] != "a:1" || got[1] != "b:2" {
		t.Fatalf("splitGateways = %v", got)
	}
}

// The gateway and worker halves as the binary wires them: credentials from the gateway's
// environment files, the live check from the directory, and a worker that listens on nothing.
func TestGatewayAndWorkerLinkWiring(t *testing.T) {
	authority, caPEM, _, err := ingress.GenerateAuthority(time.Hour)
	if err != nil {
		t.Fatal(err)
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
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	t.Setenv("SEMA_GATEWAY_INGRESS_CA", write("ca.pem", caPEM))
	t.Setenv("SEMA_GATEWAY_INGRESS_CERT", write("gw.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})))
	t.Setenv("SEMA_GATEWAY_INGRESS_KEY", write("gw.key", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})))
	client, err := gatewayIngressClient()
	if err != nil || client == nil {
		t.Fatalf("gateway ingress client: %v", err)
	}
	defer client.Close()

	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "linked "+r.URL.Path) }))
	defer app.Close()
	appPort, _ := strconv.Atoi(app.URL[strings.LastIndex(app.URL, ":")+1:])
	front, err := ingress.NewWorker(appPort, func(_ context.Context, replica string, generation int64) error {
		if replica != "r1" || generation != 1 {
			return errors.New("not serving")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	csr, err := front.NewCSR()
	if err != nil {
		t.Fatal(err)
	}
	identity := ingress.WorkerIdentity("alloc-wired", 4)
	certDER, err := authority.IssueWorker(csr, identity, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := front.Install(identity, certDER, authority.CA()); err != nil {
		t.Fatal(err)
	}

	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := probe.Addr().String()
	_ = probe.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopGateway, err := startGatewayLinks(ctx, liveEpochs{"alloc-wired": 4}, client, workerPathConfig{mode: workerPathLink, listen: listen})
	if err != nil {
		t.Fatal(err)
	}
	defer stopGateway()
	_, stopWorker, err := serveWorkerLinks(ctx, []string{listen}, front)
	if err != nil {
		t.Fatal(err)
	}
	defer stopWorker()

	transport := client.Transport(identity)
	deadline := time.Now().Add(10 * time.Second)
	for {
		request, _ := http.NewRequest(http.MethodGet, "https://unrouted.invalid:18443/hello", nil)
		request.Header.Set(ingress.ReplicaHeader, "r1")
		request.Header.Set(ingress.GenerationHeader, "1")
		response, err := transport.RoundTrip(request)
		if err == nil {
			body, _ := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if response.StatusCode != http.StatusOK || string(body) != "linked /hello" {
				t.Fatalf("reply %d %q", response.StatusCode, body)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no link within 10 s: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestLinkModeNeedsTheIngressCredential(t *testing.T) {
	if _, err := startGatewayLinks(context.Background(), liveEpochs{}, nil, workerPathConfig{mode: workerPathLink, listen: "127.0.0.1:0"}); err == nil {
		t.Fatal("link mode started without the gateway ingress credential")
	}
	stop, err := startGatewayLinks(context.Background(), nil, nil, workerPathConfig{mode: workerPathDial})
	if err != nil {
		t.Fatal(err)
	}
	stop()
}
