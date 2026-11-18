package ingress

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func gatewayCredential(t *testing.T, a *Authority, caPEM []byte) *GatewayClient {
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
	client, err := NewGatewayClient(caPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestWorkerIngressAcceptsOnlyTheGatewayAndTheServingGeneration(t *testing.T) {
	authority, caPEM, _, err := GenerateAuthority(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var leaked []string
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for name := range r.Header {
			if strings.HasPrefix(strings.ToLower(name), "x-semaphore-") {
				leaked = append(leaked, name)
			}
		}
		_, _ = io.WriteString(w, "app:"+r.URL.Path)
	}))
	defer app.Close()
	_, portText, _ := net.SplitHostPort(strings.TrimPrefix(app.URL, "http://"))
	port, _ := strconv.Atoi(portText)
	serving := map[string]int64{"replica-1": 3}
	worker, err := NewWorker(port, func(_ context.Context, replica string, generation int64) error {
		if g, ok := serving[replica]; ok && g == generation {
			return nil
		}
		return errors.New("not serving")
	})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := tls.Listen("tcp", "127.0.0.1:0", worker.TLSConfig())
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: worker, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	defer func() { _ = server.Close() }()
	url := "https://" + listener.Addr().String() + "/echo"
	gw := gatewayCredential(t, authority, caPEM)
	get := func(cfg *tls.Config, header http.Header) (int, string, error) {
		t.Helper()
		client := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}, Timeout: 5 * time.Second}
		defer client.CloseIdleConnections()
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
		req.Header = header
		resp, err := client.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body), nil
	}
	bound := http.Header{ReplicaHeader: {"replica-1"}, GenerationHeader: {"3"}, "X-Semaphore-Other": {"forged"}}
	epoch1 := WorkerIdentity("alloc-1", 1)

	// Before the first join installs a certificate, nothing is served.
	if _, _, err := get(gw.TLSConfig(epoch1), bound); err == nil {
		t.Fatal("ingress served before an epoch certificate was installed")
	}
	install := func(identity string) {
		t.Helper()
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
	}
	install(epoch1)
	if code, body, err := get(gw.TLSConfig(epoch1), bound); err != nil || code != 200 || body != "app:/echo" {
		t.Fatalf("bound gateway request: %d %q %v", code, body, err)
	}
	if len(leaked) != 0 {
		t.Fatalf("platform headers reached the app: %v", leaked)
	}
	for name, header := range map[string]http.Header{
		"no binding":         {},
		"another replica":    {ReplicaHeader: {"replica-2"}, GenerationHeader: {"3"}},
		"stale generation":   {ReplicaHeader: {"replica-1"}, GenerationHeader: {"2"}},
		"invalid generation": {ReplicaHeader: {"replica-1"}, GenerationHeader: {"x"}},
	} {
		if code, _, err := get(gw.TLSConfig(epoch1), header); err != nil || code == 200 {
			t.Fatalf("%s was forwarded: %d %v", name, code, err)
		}
	}
	// The gateway refuses any identity other than the admitted epoch.
	if _, _, err := get(gw.TLSConfig(WorkerIdentity("alloc-1", 2)), bound); err == nil {
		t.Fatal("gateway accepted another epoch's identity")
	}
	if _, _, err := get(gw.TLSConfig(WorkerIdentity("alloc-2", 1)), bound); err == nil {
		t.Fatal("gateway accepted another allocation's identity")
	}
	// The worker refuses clients without the gateway certificate.
	noCert := &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true} // #nosec G402 -- negative fixture.
	if _, _, err := get(noCert, bound); err == nil {
		t.Fatal("ingress accepted a client without a certificate")
	}
	other, otherPEM, _, err := GenerateAuthority(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	foreign := gatewayCredential(t, other, otherPEM)
	foreignCfg := foreign.TLSConfig(epoch1)
	if _, _, err := get(foreignCfg, bound); err == nil {
		t.Fatal("ingress accepted a gateway certificate from another CA")
	}
	// A worker server certificate from the right CA is not a gateway client credential.
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	csr, _ := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	workerDER, err := authority.IssueWorker(csr, WorkerIdentity("alloc-9", 1), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	impostor := gw.TLSConfig(epoch1)
	impostor.Certificates = []tls.Certificate{{Certificate: [][]byte{workerDER}, PrivateKey: key}}
	if _, _, err := get(impostor, bound); err == nil {
		t.Fatal("ingress accepted a worker certificate as a gateway")
	}
	// Plain HTTP never reaches the app.
	plain := &http.Client{Timeout: 5 * time.Second}
	if resp, err := plain.Get("http://" + listener.Addr().String() + "/echo"); err == nil {
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if strings.Contains(string(body), "app:") {
			t.Fatal("plain HTTP reached the app")
		}
	}
	// A rejoin rotates the certificate: the old epoch identity is no longer served.
	epoch2 := WorkerIdentity("alloc-1", 2)
	install(epoch2)
	if _, _, err := get(gw.TLSConfig(epoch1), bound); err == nil {
		t.Fatal("previous epoch identity still served after rotation")
	}
	if code, _, err := get(gw.TLSConfig(epoch2), bound); err != nil || code != 200 {
		t.Fatalf("current epoch identity: %d %v", code, err)
	}
	// Install refuses a certificate for a key or identity it did not request.
	if err := worker.Install(WorkerIdentity("alloc-1", 3), workerDER, authority.CA()); err == nil {
		t.Fatal("installed a certificate for another identity and key")
	}
	if _, err := worker.NewCSR(); err != nil {
		t.Fatal(err)
	}
	stolen, err := authority.IssueWorker(csr, WorkerIdentity("alloc-1", 3), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Install(WorkerIdentity("alloc-1", 3), stolen, authority.CA()); err == nil {
		t.Fatal("installed a certificate for a key the worker did not generate")
	}
	if worker.Identity() != epoch2 {
		t.Fatal("refused installs changed the served identity")
	}
}

func TestAuthorityRefusesInvalidRequests(t *testing.T) {
	authority, caPEM, keyPEM, err := GenerateAuthority(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewAuthority(caPEM, keyPEM); err != nil {
		t.Fatal(err)
	}
	_, _, otherKey, err := GenerateAuthority(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewAuthority(caPEM, otherKey); err == nil {
		t.Fatal("authority accepted a mismatched key")
	}
	if _, err := authority.IssueWorker([]byte("not a csr"), WorkerIdentity("a", 1), time.Hour); err == nil {
		t.Fatal("issued from an invalid request")
	}
	key, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	csr, _ := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if _, err := authority.IssueWorker(csr, WorkerIdentity("a", 1), time.Hour); err == nil {
		t.Fatal("issued for a non-P-256 key")
	}
	p256, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	csr, _ = x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, p256)
	if _, err := authority.IssueWorker(csr, "https://example.test", time.Hour); err == nil {
		t.Fatal("issued for a non-platform identity")
	}
	if _, err := authority.IssueWorker(csr, WorkerIdentity("a", 1), 48*time.Hour); err == nil {
		t.Fatal("issued beyond the lifetime bound")
	}
}
