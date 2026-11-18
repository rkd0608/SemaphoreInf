package turnrelay

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pion/turn/v4"
)

const testSession = "0123456789abcdef0123456789abcdef"

// udpPeer stands in for the worker's ICE port: it echoes every datagram to its sender.
func udpPeer(t *testing.T, echo bool) (*net.UDPConn, chan []byte) {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	got := make(chan []byte, 16)
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			got <- append([]byte(nil), buf[:n]...)
			if echo {
				_, _ = conn.WriteTo(buf[:n], from)
			}
		}
	}()
	return conn, got
}

func addrPort(t *testing.T, a net.Addr) netip.AddrPort {
	t.Helper()
	ap, err := netip.ParseAddrPort(a.String())
	if err != nil {
		t.Fatal(err)
	}
	return ap
}

func selfSigned(t *testing.T) (*tls.Config, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "relay.test"},
		DNSNames: []string{"relay.test"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}, pool
}

// freePorts finds a run of n consecutive ports free for both UDP and TCP on loopback.
func freePorts(t *testing.T, n int) int {
	t.Helper()
	for attempt := 0; attempt < 50; attempt++ {
		l, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		base := l.LocalAddr().(*net.UDPAddr).Port
		_ = l.Close()
		if base+n > 65535 {
			continue
		}
		ok := true
		for p := base; p < base+n && ok; p++ {
			u, err1 := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: p})
			tcp, err2 := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(p)))
			ok = err1 == nil && err2 == nil
			if u != nil {
				_ = u.Close()
			}
			if tcp != nil {
				_ = tcp.Close()
			}
		}
		if ok {
			return base
		}
	}
	t.Fatal("no free port run")
	return 0
}

func newTestRelay(t *testing.T, ports int, withTLS bool) (*Relay, *x509.CertPool) {
	t.Helper()
	base := freePorts(t, ports)
	cfg := Config{
		PublicHost: "127.0.0.1", ListenIP: netip.MustParseAddr("127.0.0.1"), RelayIP: netip.MustParseAddr("127.0.0.1"),
		PortMin: base, PortMax: base + ports - 1,
	}
	var pool *x509.CertPool
	if withTLS {
		cfg.TLS, pool = selfSigned(t)
	}
	r, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r, pool
}

type turnSession struct {
	client *turn.Client
	relay  net.PacketConn
	conn   net.Conn
}

func iceURL(t *testing.T, a Assignment, scheme string) string {
	t.Helper()
	for _, server := range a.ICE.ICEServers {
		for _, u := range server.URLs {
			if strings.HasPrefix(u, scheme+":") {
				return u
			}
		}
	}
	t.Fatalf("no %s URL in %+v", scheme, a.ICE)
	return ""
}

// hostPort extracts "host:port" from "turn:host:port?transport=udp".
func hostPort(u string) string {
	u = u[strings.Index(u, ":")+1:]
	if i := strings.Index(u, "?"); i >= 0 {
		u = u[:i]
	}
	return u
}

func allocateUDP(t *testing.T, a Assignment, username, password string) (*turnSession, error) {
	t.Helper()
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := hostPort(iceURL(t, a, "turn"))
	client, err := turn.NewClient(&turn.ClientConfig{
		STUNServerAddr: server, TURNServerAddr: server, Username: username, Password: password,
		Conn: conn, RTO: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Listen(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close(); _ = conn.Close() })
	relay, err := client.Allocate()
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { _ = relay.Close() })
	return &turnSession{client: client, relay: relay}, nil
}

func allocateTLS(t *testing.T, a Assignment, pool *x509.CertPool) *turnSession {
	t.Helper()
	server := hostPort(iceURL(t, a, "turns"))
	raw, err := tls.Dial("tcp", server, &tls.Config{RootCAs: pool, ServerName: "relay.test", MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	conn := turn.NewSTUNConn(raw)
	server0 := a.ICE.ICEServers[0]
	client, err := turn.NewClient(&turn.ClientConfig{
		STUNServerAddr: server, TURNServerAddr: server, Username: server0.Username, Password: server0.Credential,
		Conn: conn, RTO: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Listen(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close(); _ = raw.Close() })
	relay, err := client.Allocate()
	if err != nil {
		t.Fatal(err)
	}
	return &turnSession{client: client, relay: relay, conn: raw}
}

func roundTrip(t *testing.T, s *turnSession, peer net.Addr, payload string) {
	t.Helper()
	if _, err := s.relay.WriteTo([]byte(payload), peer); err != nil {
		t.Fatal(err)
	}
	if err := s.relay.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1500)
	n, from, err := s.relay.ReadFrom(buf)
	if err != nil || string(buf[:n]) != payload || from.String() != peer.String() {
		t.Fatalf("relayed echo %q from %v: %v", buf[:n], from, err)
	}
}

func quiet(t *testing.T, got chan []byte, wait time.Duration) {
	t.Helper()
	select {
	case data := <-got:
		t.Fatalf("datagram reached a peer outside the grant: %q", data)
	case <-time.After(wait):
	}
}

// A session's relay forwards only to the admitted worker's exact address, over UDP and TURN
// over TLS, with relay-only ICE and per-session credentials, and counts peer traffic.
func TestRelayForwardsOnlyToTheGrantedPeer(t *testing.T) {
	r, pool := newTestRelay(t, 2, true)
	worker, _ := udpPeer(t, true)
	otherPort, otherGot := udpPeer(t, false)
	peer := addrPort(t, worker.LocalAddr())
	before := time.Now()
	a, err := r.Assign(Grant{Session: testSession, Peer: peer, Expires: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if a.ICE.ICETransportPolicy != "relay" || len(a.ICE.ICEServers) != 1 || len(a.ICE.ICEServers[0].URLs) != 2 ||
		a.ICE.ICEServers[0].Username == "" || len(a.ICE.ICEServers[0].Credential) < 32 {
		t.Fatalf("ICE configuration %+v", a.ICE)
	}
	udpURL, tlsURL := iceURL(t, a, "turn"), iceURL(t, a, "turns")
	if !strings.HasSuffix(udpURL, "?transport=udp") || !strings.HasSuffix(tlsURL, "?transport=tcp") ||
		!strings.HasPrefix(udpURL, "turn:127.0.0.1:") || hostPort(udpURL) != hostPort(tlsURL) {
		t.Fatalf("ICE URLs %q %q", udpURL, tlsURL)
	}
	if _, err := r.Assign(Grant{Session: testSession, Peer: peer, Expires: time.Now().Add(time.Minute)}); !errors.Is(err, ErrExists) {
		t.Fatalf("second relay for one session: %v", err)
	}
	cred := a.ICE.ICEServers[0]
	if _, err := allocateUDP(t, a, cred.Username, "wrong-"+cred.Credential); err == nil {
		t.Fatal("allocation with a wrong credential")
	}
	if _, err := allocateUDP(t, a, "ffffffffffffffffffffffffffffffff", cred.Credential); err == nil {
		t.Fatal("allocation with another session's name")
	}

	s, err := allocateUDP(t, a, cred.Username, cred.Credential)
	if err != nil {
		t.Fatal(err)
	}
	roundTrip(t, s, worker.LocalAddr(), "media-1")
	// Same worker IP, another port: TURN permits the IP, the relay socket drops the datagram.
	if _, err := s.relay.WriteTo([]byte("stray"), otherPort.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	quiet(t, otherGot, 300*time.Millisecond)
	// Another IP: the permission itself is refused.
	if err := s.client.CreatePermission(&net.UDPAddr{IP: net.IPv4(10, 255, 255, 1), Port: int(peer.Port())}); err == nil {
		t.Fatal("permission granted for an address outside the grant")
	}
	// Unsolicited datagrams from another source to the relay address are dropped.
	if _, err := otherPort.WriteTo([]byte("inject"), s.relay.LocalAddr()); err != nil {
		t.Fatal(err)
	}

	tlsSession := allocateTLS(t, a, pool)
	roundTrip(t, tlsSession, worker.LocalAddr(), "media-over-tls")

	time.Sleep(100 * time.Millisecond)
	stats, ok := r.Stats(testSession)
	if !ok || stats.PeerBytesOut < int64(len("media-1")+len("media-over-tls")) || stats.PeerBytesIn < stats.PeerBytesOut ||
		stats.Dropped < 2 || stats.LastPeerActivity.Before(before) || stats.Allocations != 2 || stats.Closed {
		t.Fatalf("stats %+v", stats)
	}
}

// Revocation closes the session's listener, relay sockets and TLS connections before it
// returns, refuses the credential afterwards and frees the port.
func TestRevokeConfirmsClosure(t *testing.T) {
	r, pool := newTestRelay(t, 1, true)
	worker, workerGot := udpPeer(t, true)
	peer := addrPort(t, worker.LocalAddr())
	a, err := r.Assign(Grant{Session: testSession, Peer: peer, Expires: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	cred := a.ICE.ICEServers[0]
	s, err := allocateUDP(t, a, cred.Username, cred.Credential)
	if err != nil {
		t.Fatal(err)
	}
	roundTrip(t, s, worker.LocalAddr(), "before")
	<-workerGot
	tlsSession := allocateTLS(t, a, pool)
	if _, err := r.Assign(Grant{Session: strings.Repeat("ab", 16), Peer: peer, Expires: time.Now().Add(time.Minute)}); !errors.Is(err, ErrNoPorts) {
		t.Fatalf("assignment beyond the port range: %v", err)
	}
	if err := r.Revoke(testSession); err != nil {
		t.Fatal(err)
	}
	if err := r.Revoke(testSession); err != nil {
		t.Fatalf("revocation is idempotent: %v", err)
	}
	_, _ = s.relay.WriteTo([]byte("after"), worker.LocalAddr())
	quiet(t, workerGot, 300*time.Millisecond)
	if err := tlsSession.conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := tlsSession.conn.Read(make([]byte, 1)); err == nil || errors.Is(err, context.DeadlineExceeded) || isTimeout(err) {
		t.Fatalf("TLS client connection survived revocation: %v", err)
	}
	if stats, ok := r.Stats(testSession); !ok || !stats.Closed || stats.Allocations != 0 {
		t.Fatalf("revoked stats %+v %t", stats, ok)
	}
	next, err := r.Assign(Grant{Session: strings.Repeat("ab", 16), Peer: peer, Expires: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatalf("port not freed: %v", err)
	}
	if _, err := allocateUDP(t, next, cred.Username, cred.Credential); err == nil {
		t.Fatal("revoked credential allocated on the reused port")
	}
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// A relay closes itself at its grant's expiry even if nobody revokes it.
func TestRelayExpiresOnItsOwn(t *testing.T) {
	r, _ := newTestRelay(t, 1, false)
	worker, workerGot := udpPeer(t, true)
	a, err := r.Assign(Grant{Session: testSession, Peer: addrPort(t, worker.LocalAddr()), Expires: time.Now().Add(400 * time.Millisecond)})
	if err != nil {
		t.Fatal(err)
	}
	if len(a.ICE.ICEServers[0].URLs) != 1 {
		t.Fatalf("TURN over TLS offered without a certificate: %+v", a.ICE)
	}
	cred := a.ICE.ICEServers[0]
	s, err := allocateUDP(t, a, cred.Username, cred.Credential)
	if err != nil {
		t.Fatal(err)
	}
	roundTrip(t, s, worker.LocalAddr(), "live")
	<-workerGot
	deadline := time.Now().Add(3 * time.Second)
	for {
		if stats, _ := r.Stats(testSession); stats.Closed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("relay outlived its grant")
		}
		time.Sleep(20 * time.Millisecond)
	}
	_, _ = s.relay.WriteTo([]byte("late"), worker.LocalAddr())
	quiet(t, workerGot, 300*time.Millisecond)
}

func TestGrantValidation(t *testing.T) {
	r, _ := newTestRelay(t, 1, false)
	peer := netip.MustParseAddrPort("127.0.0.1:40000")
	for name, g := range map[string]Grant{
		"bad session":   {Session: "nothex", Peer: peer, Expires: time.Now().Add(time.Minute)},
		"no peer":       {Session: testSession, Expires: time.Now().Add(time.Minute)},
		"peer port 0":   {Session: testSession, Peer: netip.MustParseAddrPort("127.0.0.1:0"), Expires: time.Now().Add(time.Minute)},
		"expired":       {Session: testSession, Peer: peer, Expires: time.Now().Add(-time.Second)},
		"too long":      {Session: testSession, Peer: peer, Expires: time.Now().Add(25 * time.Hour)},
		"multicast":     {Session: testSession, Peer: netip.MustParseAddrPort("224.0.0.1:40000"), Expires: time.Now().Add(time.Minute)},
		"unspecified":   {Session: testSession, Peer: netip.MustParseAddrPort("0.0.0.0:40000"), Expires: time.Now().Add(time.Minute)},
		"ipv6 peer now": {Session: testSession, Peer: netip.MustParseAddrPort("[::1]:40000"), Expires: time.Now().Add(time.Minute)},
	} {
		if _, err := r.Assign(g); !errors.Is(err, ErrInvalidGrant) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for name, cfg := range map[string]Config{
		"no host":     {ListenIP: netip.MustParseAddr("127.0.0.1"), RelayIP: netip.MustParseAddr("127.0.0.1"), PortMin: 50000, PortMax: 50001},
		"no relay ip": {PublicHost: "h", ListenIP: netip.MustParseAddr("127.0.0.1"), PortMin: 50000, PortMax: 50001},
		"bad range":   {PublicHost: "h", ListenIP: netip.MustParseAddr("127.0.0.1"), RelayIP: netip.MustParseAddr("127.0.0.1"), PortMin: 50001, PortMax: 50000},
	} {
		if _, err := New(cfg); err == nil {
			t.Fatalf("config %s accepted", name)
		}
	}
}
