package ingress

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// poolFixture is a worker ingress in front of an echo app, with an installed epoch identity.
type poolFixture struct {
	gw       *GatewayClient
	worker   *Worker
	url      string
	identity string
	checks   atomic.Int64 // serving checks the ingress ran
	appHits  atomic.Int64 // requests that reached the app
	install  func(identity string)
}

func newPoolFixture(t *testing.T) *poolFixture {
	t.Helper()
	authority, caPEM, _, err := GenerateAuthority(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	f := &poolFixture{identity: WorkerIdentity("alloc-pool", 1)}
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.appHits.Add(1)
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			kind, data, err := conn.Read(r.Context())
			if err == nil {
				_ = conn.Write(r.Context(), kind, data)
			}
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(app.Close)
	_, portText, _ := net.SplitHostPort(strings.TrimPrefix(app.URL, "http://"))
	port, _ := strconv.Atoi(portText)
	f.worker, err = NewWorker(port, func(context.Context, string, int64) error {
		f.checks.Add(1)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	f.install = func(identity string) {
		t.Helper()
		csr, err := f.worker.NewCSR()
		if err != nil {
			t.Fatal(err)
		}
		cert, err := authority.IssueWorker(csr, identity, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.worker.Install(identity, cert, authority.CA()); err != nil {
			t.Fatal(err)
		}
	}
	f.install(f.identity)
	listener, err := tls.Listen("tcp", "127.0.0.1:0", f.worker.TLSConfig())
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: f.worker, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	f.url = "https://" + listener.Addr().String()
	f.gw = gatewayCredential(t, authority, caPEM)
	t.Cleanup(f.gw.Close)
	return f
}

var bindingHeaders = http.Header{ReplicaHeader: {"replica-1"}, GenerationHeader: {"1"}}

// get sends one bound request on transport and reports whether it reused a connection.
func get(t *testing.T, transport *http.Transport, target string) (reused bool, err error) {
	t.Helper()
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused },
	})
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, target+"/x", nil)
	req.Header = bindingHeaders.Clone()
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return false, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return reused, errors.New("status " + resp.Status)
	}
	return reused, nil
}

func TestPooledTransportReusesTheConnectionAndStillChecksEveryRequest(t *testing.T) {
	f := newPoolFixture(t)
	transport := f.gw.Transport(f.identity)
	if f.gw.Transport(f.identity) != transport {
		t.Fatal("same identity got a second transport")
	}
	if reused, err := get(t, transport, f.url); err != nil || reused {
		t.Fatalf("first request: reused=%v err=%v", reused, err)
	}
	if reused, err := get(t, transport, f.url); err != nil || !reused {
		t.Fatalf("second request did not reuse the connection: reused=%v err=%v", reused, err)
	}
	if got := f.checks.Load(); got != 2 {
		t.Fatalf("ingress ran %d serving checks for 2 requests on one connection", got)
	}
}

func TestPoolNeverCrossesWorkerIncarnations(t *testing.T) {
	f := newPoolFixture(t)
	if _, err := get(t, f.gw.Transport(f.identity), f.url); err != nil {
		t.Fatal(err)
	}
	// The worker rotates to epoch 2 on the same address. The old identity's pooled connection
	// is still open, but a session for epoch 2 uses a different transport and verifies anew.
	next := WorkerIdentity("alloc-pool", 2)
	if f.gw.Transport(next) == f.gw.Transport(f.identity) {
		t.Fatal("two epoch identities share a transport")
	}
	f.install(next)
	if reused, err := get(t, f.gw.Transport(next), f.url); err != nil || reused {
		t.Fatalf("new epoch: reused=%v err=%v", reused, err)
	}
	// A fresh dial for the old identity now meets the epoch-2 certificate and is refused.
	f.gw.Transport(f.identity).CloseIdleConnections()
	if _, err := get(t, f.gw.Transport(f.identity), f.url); err == nil {
		t.Fatal("old epoch identity accepted the rotated worker")
	}
}

func TestWarmLeavesAnIdleConnectionWithoutReachingTheAppOrTheControlPlane(t *testing.T) {
	f := newPoolFixture(t)
	transport := f.gw.Transport(f.identity)
	f.gw.Warm(f.url, f.identity, false)
	deadline := time.Now().Add(5 * time.Second)
	for f.gw.pool.warmingFor(f.identity) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if f.checks.Load() != 0 || f.appHits.Load() != 0 {
		t.Fatalf("warm reached the serving check (%d) or the app (%d)", f.checks.Load(), f.appHits.Load())
	}
	if reused, err := get(t, transport, f.url); err != nil || !reused {
		t.Fatalf("first session after warm-up: reused=%v err=%v", reused, err)
	}
}

func TestWebSocketUpgradeTakesAPooledConnection(t *testing.T) {
	f := newPoolFixture(t)
	transport := f.gw.Transport(f.identity)
	// A plain request's idle connection is in another class and cannot serve an upgrade.
	if _, err := get(t, transport, f.url); err != nil {
		t.Fatal(err)
	}
	f.gw.Warm(f.url, f.identity, true)
	deadline := time.Now().Add(5 * time.Second)
	for f.gw.pool.warmingFor(f.identity) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	var reused bool
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused },
	})
	conn, _, err := websocket.Dial(ctx, "wss"+strings.TrimPrefix(f.url, "https")+"/ws", &websocket.DialOptions{
		HTTPClient: &http.Client{Transport: transport}, HTTPHeader: bindingHeaders.Clone(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	if !reused {
		t.Fatal("the WebSocket upgrade did not take the warmed connection")
	}
	if err := conn.Write(t.Context(), websocket.MessageText, []byte("hi")); err != nil {
		t.Fatal(err)
	}
	if _, data, err := conn.Read(t.Context()); err != nil || string(data) != "hi" {
		t.Fatalf("echo over the upgraded pooled connection: %q %v", data, err)
	}
}

func TestPoolEvictsIdleAndBoundsIdentities(t *testing.T) {
	source := staticTLS{}
	pool := NewTransportPool(source)
	var mu sync.Mutex
	now := time.Unix(1_000_000, 0)
	pool.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }

	pool.Transport("old")
	advance(2*poolIdleTimeout + time.Second)
	pool.Transport("new")
	if pool.Idle("old") || !pool.Idle("new") {
		t.Fatal("an identity unused for two idle timeouts was kept")
	}
	for i := range poolMaxIdentities + 10 {
		advance(time.Millisecond)
		pool.Transport("id-" + strconv.Itoa(i))
	}
	pool.mu.Lock()
	held := len(pool.entries)
	pool.mu.Unlock()
	if held > poolMaxIdentities {
		t.Fatalf("pool holds %d identities, bound %d", held, poolMaxIdentities)
	}
	if pool.Idle("id-0") || !pool.Idle("id-"+strconv.Itoa(poolMaxIdentities+9)) {
		t.Fatal("eviction did not drop the least recently used identity first")
	}
	pool.Close()
	if pool.Idle("id-" + strconv.Itoa(poolMaxIdentities+9)) {
		t.Fatal("closed pool still holds identities")
	}
	if pool.Transport("after-close") == nil || pool.Idle("after-close") {
		t.Fatal("a closed pool must still serve, without pooling")
	}
}

type staticTLS struct{}

func (staticTLS) TLSConfig(string) *tls.Config { return &tls.Config{MinVersion: tls.VersionTLS13} }
