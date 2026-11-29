package ingress

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// WarmHeader marks a gateway request that only opens a mutual TLS connection to the worker
// ingress (plan 24 A3). The ingress answers it at once, before any replica binding check or
// control-plane call, and never forwards it to the app.
const WarmHeader = "X-Semaphore-Ingress-Warm"

// Pool bounds (plan 24 A3).
const (
	// poolIdleTimeout closes idle connections and later drops a transport nobody used.
	poolIdleTimeout = 90 * time.Second
	// poolIdlePerWorker is the idle connections kept per worker identity.
	poolIdlePerWorker = 4
	// poolMaxIdentities bounds the identities held; the least recently used goes first.
	poolMaxIdentities = 1024
	poolWarmTimeout   = 5 * time.Second
)

// TLSConfigSource supplies the mutual TLS client configuration for one worker identity.
type TLSConfigSource interface {
	TLSConfig(identity string) *tls.Config
}

// TransportPool keeps one long-lived transport per worker epoch identity, so sessions reuse
// gateway-to-worker connections instead of paying a TCP and TLS handshake each. The key is the
// identity, which names one allocation epoch: a rotated or replaced worker gets a new identity,
// so a connection verified for one incarnation is never used for another. Replica and
// generation binding stays per request and is still checked by the ingress every time.
//
// There is deliberately no TLS session cache: a resumed session would reuse the peer
// certificate checked for an earlier epoch after the same worker process rotated to a new
// one. Pooled connections already avoid most handshakes.
type TransportPool struct {
	source TLSConfigSource
	now    func() time.Time
	// links, when set, replaces the TCP and TLS dial with a stream on the worker's link.
	links StreamDialer

	mu      sync.Mutex
	entries map[string]*poolEntry
	closed  bool
}

type poolEntry struct {
	transport *http.Transport
	lastUsed  time.Time
	// warming is per idle-connection class: Go pools WebSocket upgrade connections apart from
	// plain requests (the connect key includes "HTTP/1 only"), so each class is warmed apart.
	warming [2]bool
}

// NewTransportPool builds an empty pool over source.
func NewTransportPool(source TLSConfigSource) *TransportPool {
	return &TransportPool{source: source, now: time.Now, entries: map[string]*poolEntry{}}
}

// Transport returns the shared transport for identity. Callers must not close it; they may
// keep using it after the pool evicts it (only its idle connections are closed).
func (p *TransportPool) Transport(identity string) *http.Transport {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	if entry, ok := p.entries[identity]; ok && !p.closed {
		entry.lastUsed = now
		return entry.transport
	}
	transport := p.newTransport(identity)
	if p.closed {
		return transport // a closing gateway still serves the caller, without pooling
	}
	p.sweepLocked(now)
	p.entries[identity] = &poolEntry{transport: transport, lastUsed: now}
	return transport
}

// StreamDialer opens one stream to the worker epoch identity over a link the worker opened
// (ADR-120). The link's mutual TLS already authenticated both sides, so the stream carries
// plain HTTP and the transport treats it as the TLS connection.
type StreamDialer func(ctx context.Context, identity string) (net.Conn, error)

func (p *TransportPool) useLinks(dial StreamDialer) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.links = dial
}

func (p *TransportPool) newTransport(identity string) *http.Transport {
	if p.links != nil {
		dial := p.links
		return &http.Transport{
			DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dial(ctx, identity)
			},
			// A plain-HTTP URL must never reach the network directly: in link mode the only
			// path to a worker is its link.
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				return nil, errors.New("ingress: worker links carry https endpoints only")
			},
			Proxy:               nil,
			ForceAttemptHTTP2:   false,
			MaxIdleConnsPerHost: poolIdlePerWorker,
			IdleConnTimeout:     poolIdleTimeout,
		}
	}
	return &http.Transport{
		TLSClientConfig:     p.source.TLSConfig(identity),
		ForceAttemptHTTP2:   false,
		MaxIdleConnsPerHost: poolIdlePerWorker,
		IdleConnTimeout:     poolIdleTimeout,
		TLSHandshakeTimeout: 10 * time.Second,
	}
}

// sweepLocked drops identities unused for two idle timeouts, then the least recently used
// ones above the bound. Their active connections are left to finish.
func (p *TransportPool) sweepLocked(now time.Time) {
	for identity, entry := range p.entries {
		if now.Sub(entry.lastUsed) > 2*poolIdleTimeout {
			entry.transport.CloseIdleConnections()
			delete(p.entries, identity)
		}
	}
	for len(p.entries) >= poolMaxIdentities {
		oldest, oldestAt := "", now
		for identity, entry := range p.entries {
			if oldest == "" || entry.lastUsed.Before(oldestAt) {
				oldest, oldestAt = identity, entry.lastUsed
			}
		}
		p.entries[oldest].transport.CloseIdleConnections()
		delete(p.entries, oldest)
	}
}

// Warm opens one idle connection to the worker behind endpoint for identity, in the
// background, unless a warm of the same class is already running. A session that took a
// pooled connection calls it so the next session finds one ready. upgrade selects the class
// WebSocket upgrades draw from. It never fails a caller; a refused or failed warm only means
// the next dial is cold.
func (p *TransportPool) Warm(endpoint, identity string, upgrade bool) {
	class := 0
	if upgrade {
		class = 1
	}
	target, err := url.Parse(endpoint)
	if err != nil || target.Scheme != "https" || target.Host == "" {
		return
	}
	p.mu.Lock()
	entry, ok := p.entries[identity]
	if !ok || p.closed || entry.warming[class] {
		p.mu.Unlock()
		return
	}
	entry.warming[class] = true
	transport := entry.transport
	p.mu.Unlock()
	go func() {
		defer func() {
			p.mu.Lock()
			entry.warming[class] = false
			p.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), poolWarmTimeout)
		defer cancel()
		warm := url.URL{Scheme: "https", Host: target.Host, Path: "/"}
		request, err := http.NewRequestWithContext(ctx, http.MethodOptions, warm.String(), nil)
		if err != nil {
			return
		}
		request.Header.Set(WarmHeader, "1")
		if upgrade {
			// Same connect key as a WebSocket dial; the ingress answers 204, never 101.
			request.Header.Set("Connection", "Upgrade")
			request.Header.Set("Upgrade", "websocket")
		}
		response, err := transport.RoundTrip(request)
		if err != nil {
			return
		}
		// Drain so the connection goes back to the idle pool.
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4<<10))
		_ = response.Body.Close()
	}()
}

// Idle reports whether identity currently has a pooled transport (for tests and status).
func (p *TransportPool) Idle(identity string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.entries[identity]
	return ok
}

// Close stops pooling and closes every idle connection.
func (p *TransportPool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	for identity, entry := range p.entries {
		entry.transport.CloseIdleConnections()
		delete(p.entries, identity)
	}
}

// warmingFor reports whether a warm-up for identity is in flight.
func (p *TransportPool) warmingFor(identity string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry, ok := p.entries[identity]
	return ok && (entry.warming[0] || entry.warming[1])
}
