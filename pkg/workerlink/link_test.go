package workerlink

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/semaphoreinf/platform/pkg/ingress"
)

type fixture struct {
	authority *ingress.Authority
	caPEM     []byte
	caKeyPEM  []byte
	roots     *x509.CertPool
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	authority, caPEM, caKeyPEM, err := ingress.GenerateAuthority(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(caPEM)
	return fixture{authority: authority, caPEM: caPEM, caKeyPEM: caKeyPEM, roots: roots}
}

func (f fixture) gatewayCert(t *testing.T) (tls.Certificate, []byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := f.authority.IssueGateway(&key.PublicKey, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return pair(t, der, key)
}

func pair(t *testing.T, der []byte, key *ecdsa.PrivateKey) (tls.Certificate, []byte, []byte) {
	t.Helper()
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return cert, certPEM, keyPEM
}

// install joins front at epoch and returns its identity.
func (f fixture) install(t *testing.T, front *ingress.Worker, allocation string, epoch int64) string {
	t.Helper()
	csr, err := front.NewCSR()
	if err != nil {
		t.Fatal(err)
	}
	identity := ingress.WorkerIdentity(allocation, epoch)
	der, err := f.authority.IssueWorker(csr, identity, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := front.Install(identity, der, f.authority.CA()); err != nil {
		t.Fatal(err)
	}
	return identity
}

// app is the replica's loopback HTTP server.
func app(t *testing.T) int {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "app:"+r.URL.Path)
	}))
	t.Cleanup(server.Close)
	port, _ := strconv.Atoi(server.URL[strings.LastIndex(server.URL, ":")+1:])
	return port
}

func liveAll(context.Context, string) error { return nil }

func startGateway(t *testing.T, f fixture, live LiveCheck) (*Gateway, string) {
	t.Helper()
	cert, _, _ := f.gatewayCert(t)
	gateway, err := NewGateway(GatewayConfig{Certificate: cert, Roots: f.roots, Live: live, MaxStreams: 4})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = gateway.Serve(listener) }()
	t.Cleanup(func() { _ = gateway.Close() })
	return gateway, listener.Addr().String()
}

// startWorker runs front's links to address and serves their streams.
func startWorker(t *testing.T, front *ingress.Worker, addresses ...string) *Worker {
	t.Helper()
	links, err := NewWorker(WorkerConfig{Gateways: addresses, Credential: front.LinkCredential})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go links.Run(ctx)
	server := &http.Server{Handler: front, ConnContext: ConnContext, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(links) }()
	t.Cleanup(func() {
		cancel()
		_ = links.Close()
		_ = server.Close()
	})
	return links
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func serving(replica string, generation int64) ingress.ServingCheck {
	return func(_ context.Context, r string, g int64) error {
		if r != replica || g != generation {
			return errors.New("not serving")
		}
		return nil
	}
}

func gatewayClient(t *testing.T, f fixture, gateway *Gateway) *ingress.GatewayClient {
	t.Helper()
	_, certPEM, keyPEM := f.gatewayCert(t)
	client, err := ingress.NewGatewayClient(f.caPEM, certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	client.UseLinks(gateway.Dial)
	t.Cleanup(client.Close)
	return client
}

func get(t *testing.T, transport *http.Transport, path, replica string, generation int64) (*http.Response, string) {
	t.Helper()
	// The host is never dialed: the transport opens a link stream instead.
	request, err := http.NewRequest(http.MethodGet, "https://worker.invalid:18443"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set(ingress.ReplicaHeader, replica)
	request.Header.Set(ingress.GenerationHeader, strconv.FormatInt(generation, 10))
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, _ := io.ReadAll(response.Body)
	return response, string(body)
}

func TestLinkCarriesRequestsToTheServingReplicaOnly(t *testing.T) {
	f := newFixture(t)
	front, err := ingress.NewWorker(app(t), serving("r1", 3))
	if err != nil {
		t.Fatal(err)
	}
	identity := f.install(t, front, "alloc-1", 1)
	gateway, address := startGateway(t, f, liveAll)
	startWorker(t, front, address)
	waitFor(t, "link", func() bool { return gateway.Has(identity) })

	transport := gatewayClient(t, f, gateway).Transport(identity)
	response, body := get(t, transport, "/hello", "r1", 3)
	if response.StatusCode != http.StatusOK || body != "app:/hello" {
		t.Fatalf("serving replica: %d %q", response.StatusCode, body)
	}
	response, _ = get(t, transport, "/hello", "r1", 2)
	if response.StatusCode != http.StatusConflict || response.Header.Get(ingress.RefusalHeader) != ingress.RefusalNotServing {
		t.Fatalf("stale generation: %d %q", response.StatusCode, response.Header.Get(ingress.RefusalHeader))
	}
	// Warm-up is answered by the ingress over the link, never forwarded.
	warm, _ := http.NewRequest(http.MethodOptions, "https://worker.invalid:18443/", nil)
	warm.Header.Set(ingress.WarmHeader, "1")
	warmed, err := transport.RoundTrip(warm)
	if err != nil {
		t.Fatal(err)
	}
	_ = warmed.Body.Close()
	if warmed.StatusCode != http.StatusNoContent {
		t.Fatalf("warm-up: %d", warmed.StatusCode)
	}
}

func TestDialWithoutLinkIsNoLink(t *testing.T) {
	f := newFixture(t)
	gateway, _ := startGateway(t, f, liveAll)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := gateway.Dial(ctx, ingress.WorkerIdentity("missing", 1)); !errors.Is(err, ErrNoLink) {
		t.Fatalf("dial without link: %v", err)
	}
}

func TestGatewayRefusesDeadEpochs(t *testing.T) {
	f := newFixture(t)
	front, _ := ingress.NewWorker(app(t), serving("r1", 1))
	identity := f.install(t, front, "alloc-dead", 1)
	checked := make(chan string, 16)
	gateway, address := startGateway(t, f, func(_ context.Context, id string) error {
		checked <- id
		return errors.New("epoch ended")
	})
	startWorker(t, front, address)
	select {
	case got := <-checked:
		if got != identity {
			t.Fatalf("live check got %q", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("live check never ran")
	}
	time.Sleep(100 * time.Millisecond)
	if gateway.Has(identity) {
		t.Fatal("dead epoch holds a link")
	}
}

// rawWorker dials the gateway with an arbitrary client certificate.
func rawWorker(t *testing.T, address string, cert tls.Certificate) (*tls.Conn, error) {
	t.Helper()
	conn, err := tls.Dial("tcp", address, &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert},
		InsecureSkipVerify: true, // #nosec G402 -- test client
	})
	if err != nil {
		return nil, err
	}
	// TLS 1.3 reports a refused client certificate on the first read.
	_ = conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	_, err = conn.Read(make([]byte, 1))
	_ = conn.SetReadDeadline(time.Time{})
	var netErr net.Error
	if err != nil && !(errors.As(err, &netErr) && netErr.Timeout()) {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func TestGatewayRefusesUntrustedOrNonWorkerPeers(t *testing.T) {
	f := newFixture(t)
	_, address := startGateway(t, f, liveAll)

	other := newFixture(t)
	front, _ := ingress.NewWorker(app(t), serving("r1", 1))
	other.install(t, front, "alloc-x", 1)
	foreign, _, _, _ := front.LinkCredential()
	if conn, err := rawWorker(t, address, *foreign); err == nil {
		_ = conn.Close()
		t.Fatal("a worker certificate from another CA was accepted")
	}
	gatewayCert, _, _ := f.gatewayCert(t)
	if conn, err := rawWorker(t, address, gatewayCert); err == nil {
		_ = conn.Close()
		t.Fatal("a gateway identity was accepted as a worker")
	}
}

func TestWorkerRefusesAGatewayWithoutTheGatewayIdentity(t *testing.T) {
	f := newFixture(t)
	impostor, _ := ingress.NewWorker(app(t), serving("r1", 1))
	f.install(t, impostor, "alloc-impostor", 1)
	impostorCert, _, _, _ := impostor.LinkCredential()
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{*impostorCert}, ClientAuth: tls.RequireAnyClientCert,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() { _ = conn.(*tls.Conn).Handshake(); _ = conn.Close() }()
		}
	}()
	front, _ := ingress.NewWorker(app(t), serving("r1", 1))
	f.install(t, front, "alloc-1", 1)
	cert, roots, _, _ := front.LinkCredential()
	if conn, err := dialGateway(context.Background(), listener.Addr().String(), cert, roots); err == nil {
		_ = conn.Close()
		t.Fatal("worker linked to a peer without the gateway identity")
	}
}

func TestWorkerOpenedStreamClosesTheLink(t *testing.T) {
	f := newFixture(t)
	gateway, address := startGateway(t, f, liveAll)
	front, _ := ingress.NewWorker(app(t), serving("r1", 1))
	identity := f.install(t, front, "alloc-rogue", 1)
	cert, _, _, _ := front.LinkCredential()
	conn, err := rawWorker(t, address, *cert)
	if err != nil {
		t.Fatal(err)
	}
	session, err := yamux.Server(conn, sessionConfig(DefaultMaxStreams))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()
	waitFor(t, "link", func() bool { return gateway.Has(identity) })
	stream, err := session.Open()
	if err == nil {
		_, _ = stream.Write([]byte("x"))
	}
	waitFor(t, "link closed", func() bool { return !gateway.Has(identity) })
}

func TestEpochRotationMovesToANewLinkAndDrainsTheOld(t *testing.T) {
	f := newFixture(t)
	front, _ := ingress.NewWorker(app(t), serving("r1", 1))
	first := f.install(t, front, "alloc-rot", 1)
	gateway, address := startGateway(t, f, liveAll)
	startWorker(t, front, address)
	waitFor(t, "first link", func() bool { return gateway.Has(first) })
	second := f.install(t, front, "alloc-rot", 2)
	waitFor(t, "second link", func() bool { return gateway.Has(second) })
	waitFor(t, "first link drained", func() bool { return !gateway.Has(first) })
	transport := gatewayClient(t, f, gateway).Transport(second)
	if response, body := get(t, transport, "/after", "r1", 1); response.StatusCode != http.StatusOK || body != "app:/after" {
		t.Fatalf("after rotation: %d %q", response.StatusCode, body)
	}
}

func TestDiscoveredGatewaysFollowTheJoinedEpoch(t *testing.T) {
	f := newFixture(t)
	front, err := ingress.NewWorker(app(t), serving("r1", 1))
	if err != nil {
		t.Fatal(err)
	}
	oldGateway, oldAddress := startGateway(t, f, liveAll)
	sharedGateway, sharedAddress := startGateway(t, f, liveAll)
	newGateway, newAddress := startGateway(t, f, liveAll)
	worker := startWorker(t, front)
	first := f.install(t, front, "alloc-discovery", 1)
	if err := worker.SetEpochGateways(first, nil); err == nil {
		t.Fatal("link mode accepted a join without discovery addresses")
	}
	if err := worker.SetEpochGateways(first, []string{oldAddress, sharedAddress}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "links to both first-epoch gateways", func() bool {
		return oldGateway.Has(first) && sharedGateway.Has(first)
	})
	stream, err := oldGateway.Dial(t.Context(), first)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Close() }()
	second := f.install(t, front, "alloc-discovery", 2)
	if err := worker.SetEpochGateways(second, []string{sharedAddress, newAddress}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "links to both second-epoch gateways", func() bool {
		return sharedGateway.Has(second) && newGateway.Has(second)
	})
	waitFor(t, "old gateway stops accepting new streams", func() bool {
		probe, err := oldGateway.Dial(t.Context(), first)
		if err != nil {
			return true
		}
		_ = probe.Close()
		return false
	})
	if !oldGateway.Has(first) {
		t.Fatal("rotation closed a link before its open stream finished")
	}
	_ = stream.Close()
	waitFor(t, "first-epoch links drained", func() bool {
		return !oldGateway.Has(first) && !sharedGateway.Has(first)
	})
	if oldGateway.Has(second) || newGateway.Has(first) {
		t.Fatal("an epoch connected to a gateway outside its list")
	}
}

func TestValidateGateways(t *testing.T) {
	for _, address := range []string{":18444", "host", "host:0", "host:65536", "host:https", "https://host:18444"} {
		if _, err := ValidateGateways([]string{address}); err == nil {
			t.Errorf("accepted %q", address)
		}
	}
	want := []string{"gateway.example:18444", "[::1]:18444"}
	got, err := ValidateGateways([]string{want[0], want[1], want[0]})
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("gateway addresses = %v, %v", got, err)
	}
}

func TestNewGatewayRefusesAClientOnlyGatewayCertificate(t *testing.T) {
	f := newFixture(t)
	block, _ := pem.Decode(f.caKeyPEM)
	caKey, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(f.authority.CA())
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	uri, _ := url.Parse(ingress.GatewayIdentity)
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "old gateway"},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		URIs: []*url.URL{uri},
	}, caCert, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, _, _ := pair(t, der, key)
	if _, err := NewGateway(GatewayConfig{Certificate: cert, Roots: f.roots, Live: liveAll}); err == nil {
		t.Fatal("a client-only gateway certificate was accepted for the link listener")
	}
}

func TestIngressRefusesUnverifiedPlainRequests(t *testing.T) {
	front, _ := ingress.NewWorker(app(t), serving("r1", 1))
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "http://worker/x", nil)
	request.Header.Set(ingress.ReplicaHeader, "r1")
	request.Header.Set(ingress.GenerationHeader, "1")
	front.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("plain request without a link: %d", recorder.Code)
	}
}

func TestRefusedWorkerBacksOffInsteadOfRedialingHot(t *testing.T) {
	f := newFixture(t)
	front, _ := ingress.NewWorker(app(t), serving("r1", 1))
	f.install(t, front, "alloc-refused", 1)
	var mu sync.Mutex
	checks := 0
	_, address := startGateway(t, f, func(context.Context, string) error {
		mu.Lock()
		checks++
		mu.Unlock()
		return errors.New("epoch ended")
	})
	startWorker(t, front, address)
	time.Sleep(3 * time.Second)
	mu.Lock()
	defer mu.Unlock()
	// Backoff 250 ms doubling to 5 s with jitter: at most a handful of attempts in 3 s.
	if checks < 1 || checks > 6 {
		t.Fatalf("refused worker dialed %d times in 3 s", checks)
	}
}

func TestGatewayCapsLinksPerEpoch(t *testing.T) {
	f := newFixture(t)
	gateway, address := startGateway(t, f, liveAll)
	front, _ := ingress.NewWorker(app(t), serving("r1", 1))
	identity := f.install(t, front, "alloc-many", 1)
	cert, _, _, _ := front.LinkCredential()
	var sessions []*yamux.Session
	for range MaxLinksPerIdentity + 2 {
		conn, err := rawWorker(t, address, *cert)
		if err != nil {
			t.Fatal(err)
		}
		session, err := yamux.Server(conn, sessionConfig(DefaultMaxStreams))
		if err != nil {
			t.Fatal(err)
		}
		sessions = append(sessions, session)
		t.Cleanup(func() { _ = session.Close() })
	}
	waitFor(t, "oldest links closed", func() bool {
		gateway.mu.Lock()
		held := len(gateway.links[identity])
		gateway.mu.Unlock()
		return held == MaxLinksPerIdentity && sessions[0].IsClosed() && sessions[1].IsClosed()
	})
}

func TestLinkModeTransportNeverDialsPlainHTTP(t *testing.T) {
	f := newFixture(t)
	gateway, _ := startGateway(t, f, liveAll)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("a link-mode transport reached a plain HTTP server")
	}))
	defer target.Close()
	transport := gatewayClient(t, f, gateway).Transport(ingress.WorkerIdentity("alloc-1", 1))
	request, _ := http.NewRequest(http.MethodGet, target.URL, nil)
	if response, err := transport.RoundTrip(request); err == nil {
		_ = response.Body.Close()
		t.Fatal("plain HTTP request succeeded in link mode")
	}
}
