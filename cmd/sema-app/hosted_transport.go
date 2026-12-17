package main

import (
	"crypto/tls"
	"net"
	"net/http"
	"time"
)

// HTTP/2 health checks for hosted API calls. Without them Go keeps sending requests on an HTTP/2
// connection the network has silently dropped (a laptop that slept or changed networks, a load
// balancer node that went away): each request times out and the next one reuses the same dead
// connection, so a waiting `sema-app deploy` printed "status read failed, retrying" until the
// process was restarted. With a ping after hostedPingAfter of silence, a connection that does not
// answer within hostedPingTimeout is closed and the next request dials a new one.
const (
	hostedPingAfter   = 15 * time.Second
	hostedPingTimeout = 10 * time.Second
)

// hostedTransport is shared by every hosted API client in this process, so connections are reused
// across polls and the health checks apply to all of them.
var hostedTransport = newHostedTransport(nil)

// newHostedTransport is http.DefaultTransport with HTTP/2 health checks and TCP keep-alives.
// config nil uses the system roots.
func newHostedTransport(config *tls.Config) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = config
	t.ForceAttemptHTTP2 = true
	t.DialContext = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 15 * time.Second}).DialContext
	t.HTTP2 = &http.HTTP2Config{SendPingTimeout: hostedPingAfter, PingTimeout: hostedPingTimeout}
	return t
}
