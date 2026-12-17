package main

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// freezingProxy forwards TCP to a backend until freeze is called. After that, every connection it
// already accepted stays open but carries no more bytes in either direction, as when a laptop
// sleeps, changes networks or a load balancer node goes away without a reset. Connections
// accepted after the freeze forward normally.
type freezingProxy struct {
	ln      net.Listener
	backend string
	mu      sync.Mutex
	frozen  []chan struct{}
	conns   []net.Conn
}

func newFreezingProxy(t *testing.T, backend string) *freezingProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &freezingProxy{ln: ln, backend: backend}
	go p.serve()
	t.Cleanup(func() {
		_ = ln.Close()
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, c := range p.conns {
			_ = c.Close()
		}
	})
	return p
}

func (p *freezingProxy) serve() {
	for {
		client, err := p.ln.Accept()
		if err != nil {
			return
		}
		server, err := net.Dial("tcp", p.backend)
		if err != nil {
			_ = client.Close()
			continue
		}
		stop := make(chan struct{})
		p.mu.Lock()
		p.frozen = append(p.frozen, stop)
		p.conns = append(p.conns, client, server)
		p.mu.Unlock()
		go pipeUntil(server, client, stop)
		go pipeUntil(client, server, stop)
	}
}

// pipeUntil copies src to dst until stop closes; then it keeps reading src and drops the bytes.
func pipeUntil(dst, src net.Conn, stop <-chan struct{}) {
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			select {
			case <-stop:
			default:
				if _, werr := dst.Write(buf[:n]); werr != nil {
					return
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *freezingProxy) freeze() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, stop := range p.frozen {
		close(stop)
	}
	p.frozen = nil
}

// TestHostedClientRecoversFromAFrozenConnection reproduces the v0.1.3 report: a deploy wait
// that printed "status read failed, retrying" forever while a fresh process worked. The first
// poll opens one HTTP/2 connection; the network then silently drops it. Every later poll must
// stop reusing that connection and reach the API on a new one within a bounded number of polls.
func TestHostedClientRecoversFromAFrozenConnection(t *testing.T) {
	api := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":{}}`)
	}))
	api.EnableHTTP2 = true
	api.StartTLS()
	defer api.Close()
	proxy := newFreezingProxy(t, api.Listener.Addr().String())

	transport := newHostedTransport(&tls.Config{RootCAs: api.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs, ServerName: "example.com"})
	transport.HTTP2.SendPingTimeout = 200 * time.Millisecond
	transport.HTTP2.PingTimeout = 200 * time.Millisecond
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 500 * time.Millisecond}
	url := "https://" + proxy.ln.Addr().String() + "/v1/orgs/org/apps/app?view=runtime"

	poll := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.ProtoMajor != 2 {
			t.Fatalf("protocol %s, want HTTP/2", resp.Proto)
		}
		_, err = io.ReadAll(resp.Body)
		return err
	}
	if err := poll(); err != nil {
		t.Fatalf("first poll: %v", err)
	}
	proxy.freeze()
	for attempt := 1; attempt <= 8; attempt++ {
		if err := poll(); err == nil {
			return
		} else {
			t.Logf("poll %d after the freeze: %v", attempt, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the client kept using the frozen connection; a waiting deploy would retry forever")
}

// The production client must carry the health checks the reproduction relies on.
func TestHostedClientChecksConnectionHealth(t *testing.T) {
	client := hostedHTTPClient()
	transport, ok := client.Transport.(*http.Transport)
	if !ok || transport != hostedTransport {
		t.Fatalf("hosted client transport = %T, want the shared hosted transport", client.Transport)
	}
	if transport.HTTP2 == nil || transport.HTTP2.SendPingTimeout <= 0 || transport.HTTP2.PingTimeout <= 0 {
		t.Fatalf("hosted transport has no HTTP/2 health checks: %+v", transport.HTTP2)
	}
	if limit := transport.HTTP2.SendPingTimeout + transport.HTTP2.PingTimeout; limit >= client.Timeout {
		t.Fatalf("a dead connection is found after %s, not within one %s request", limit, client.Timeout)
	}
}
