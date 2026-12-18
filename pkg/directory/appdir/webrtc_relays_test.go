package appdir

import (
	"context"
	"errors"
	"net"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/turn/v4"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/turnrelay"
)

// realRelay runs the platform relay and its control API in process.
func realRelay(t *testing.T) (*turnrelay.Relay, WebRTCRelays) {
	t.Helper()
	probe, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := probe.LocalAddr().(*net.UDPAddr).Port
	_ = probe.Close()
	relay, err := turnrelay.New(turnrelay.Config{
		PublicHost: "127.0.0.1", ListenIP: netip.MustParseAddr("127.0.0.1"), RelayIP: netip.MustParseAddr("127.0.0.1"),
		PortMin: port, PortMax: port,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = relay.Close() })
	token := strings.Repeat("t", 40)
	handler, err := turnrelay.ControlHandler(relay, token)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := turnrelay.NewClient(server.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	return relay, TURNRelays{Relays: []RelayControl{client}}
}

func (f *webrtcFixture) relayState(t *testing.T, ctx context.Context, session string) (assigned, revoked bool) {
	t.Helper()
	if err := f.s.pool.QueryRow(ctx, `
SELECT relay_assigned_at IS NOT NULL, relay_revoked_at IS NOT NULL FROM app_webrtc_attachments WHERE session_id=$1`,
		session).Scan(&assigned, &revoked); err != nil {
		t.Fatal(err)
	}
	return assigned, revoked
}

// A session gets a relay scoped to its worker's ICE address that lives until the session can
// no longer run. Releasing the session revokes the relay, confirmed by the relay itself.
func TestPgWebRTCRelayIsScopedToTheWorkerAndRevokedAtRelease(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	relay, relays := realRelay(t)
	f := newWebRTCFixture(t, ctx, "webrtc", relays)
	session, err := f.a.CreateWebRTCSession(ctx, f.grant(t, ctx), f.app)
	if err != nil {
		t.Fatal(err)
	}
	if session.ICE.ICETransportPolicy != "relay" || len(session.ICE.ICEServers) != 1 ||
		!strings.HasPrefix(session.ICE.ICEServers[0].URLs[0], "turn:127.0.0.1:") {
		t.Fatalf("session ICE %+v", session.ICE)
	}
	stats, ok := relay.Stats(session.SessionID)
	if !ok || stats.Closed {
		t.Fatalf("relay not assigned: %+v", stats)
	}
	// The relay outlives the longest possible session: attach window, handshake, maximum duration.
	want := session.AttachExpiresAt.Add(grantHandshakeTimeout + session.MaxDuration)
	if d := stats.Expires.Sub(want); d < -time.Second || d > time.Second {
		t.Fatalf("relay expiry %s, want %s", stats.Expires, want)
	}
	if assigned, revoked := f.relayState(t, ctx, session.SessionID); !assigned || revoked {
		t.Fatalf("relay state assigned=%t revoked=%t", assigned, revoked)
	}
	lease, err := f.b.AttachWebRTC(ctx, session.AttachTicket, f.app, session.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if lease.ICEAddress != f.ice {
		t.Fatalf("lease ICE address %q", lease.ICEAddress)
	}
	if err := f.b.BeginUpstream(ctx, lease, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := f.b.Connected(ctx, lease); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.b.LastActivity(ctx, lease); ok {
		t.Fatal("activity reported before any media")
	}
	before := time.Now()
	relayed, worker := relayMedia(t, session.ICE, f.ice)
	<-f.iceGot
	if last, ok := f.b.LastActivity(ctx, lease); !ok || last.Before(before) {
		t.Fatalf("relayed media not reported as activity: %s %t", last, ok)
	}
	if err := f.b.Release(ctx, lease, "client_closed", true); err != nil {
		t.Fatal(err)
	}
	_, _ = relayed.WriteTo([]byte("after"), worker)
	select {
	case data := <-f.iceGot:
		t.Fatalf("media reached the worker after revocation: %q", data)
	case <-time.After(300 * time.Millisecond):
	}
	if stats, _ := relay.Stats(session.SessionID); !stats.Closed {
		t.Fatalf("relay open after release: %+v", stats)
	}
	if _, revoked := f.relayState(t, ctx, session.SessionID); !revoked {
		t.Fatal("confirmed revocation not recorded")
	}
}

type recordingRelays struct {
	mu            sync.Mutex
	setUps        []appcontrol.Lease
	expires       []time.Time
	revokes       []string
	failRevokes   int
	activity      time.Time
	activityCalls int
}

func (r *recordingRelays) SetUp(_ context.Context, lease appcontrol.Lease, expires time.Time) (appcontrol.ICEConfiguration, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setUps, r.expires = append(r.setUps, lease), append(r.expires, expires)
	return appcontrol.ICEConfiguration{ICETransportPolicy: "relay", ICEServers: []appcontrol.ICEServer{{URLs: []string{"turn:relay.test:1"}}}}, nil
}

func (r *recordingRelays) Revoke(_ context.Context, session string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.revokes = append(r.revokes, session)
	if r.failRevokes > 0 {
		r.failRevokes--
		return errors.New("relay unreachable")
	}
	return nil
}

func (r *recordingRelays) LastActivity(context.Context, string) (time.Time, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.activityCalls++
	return r.activity, nil
}

func (r *recordingRelays) revoked() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.revokes...)
}

// Every other ending (abandonment here) is revoked by the reconciler, which retries an
// unconfirmed revocation until the relay confirms it.
func TestPgWebRTCRelayRevocationIsReconciledUntilConfirmed(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	relays := &recordingRelays{failRevokes: 1}
	f := newWebRTCFixture(t, ctx, "webrtc", relays)
	session, err := f.a.CreateWebRTCSession(ctx, f.grant(t, ctx), f.app)
	if err != nil {
		t.Fatal(err)
	}
	if len(relays.setUps) != 1 || relays.setUps[0].ICEAddress != f.ice || relays.setUps[0].SessionID != session.SessionID {
		t.Fatalf("relay set up for %+v", relays.setUps)
	}
	// A live session is never revoked by the reconciler.
	if err := f.b.reconcileRelays(ctx); err != nil {
		t.Fatal(err)
	}
	if got := relays.revoked(); len(got) != 0 {
		t.Fatalf("live relay revoked: %v", got)
	}
	if _, err := f.s.pool.Exec(ctx, "UPDATE app_webrtc_attachments SET attach_deadline=now()-interval '1 second' WHERE session_id=$1", session.SessionID); err != nil {
		t.Fatal(err)
	}
	member, _ := f.b.current()
	if err := f.s.sweepAbandonedGrants(ctx, member); err != nil {
		t.Fatal(err)
	}
	if err := f.b.reconcileRelays(ctx); err == nil {
		t.Fatal("failed revocation reported as reconciled")
	}
	if _, revoked := f.relayState(t, ctx, session.SessionID); revoked {
		t.Fatal("unconfirmed revocation recorded")
	}
	if err := f.b.reconcileRelays(ctx); err != nil {
		t.Fatal(err)
	}
	if _, revoked := f.relayState(t, ctx, session.SessionID); !revoked {
		t.Fatal("confirmed revocation not recorded")
	}
	if err := f.b.reconcileRelays(ctx); err != nil {
		t.Fatal(err)
	}
	if got := relays.revoked(); len(got) != 2 || got[0] != session.SessionID || got[1] != session.SessionID {
		t.Fatalf("revocations %v", got)
	}
}

// A relay setup failure is revoked as well, in case the relay was created before the error.
func TestPgWebRTCRelaySetupFailureIsRevoked(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	relays := &failingRelays{}
	f := newWebRTCFixture(t, ctx, "webrtc", relays)
	if _, err := f.a.CreateWebRTCSession(ctx, f.grant(t, ctx), f.app); !errors.Is(err, appcontrol.ErrRelayUnavailable) {
		t.Fatal(err)
	}
	var id string
	if err := f.s.pool.QueryRow(ctx, "SELECT session_id FROM app_sessions").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if assigned, revoked := f.relayState(t, ctx, id); !assigned || !revoked || relays.revokes != 1 {
		t.Fatalf("relay after failed setup: assigned=%t revoked=%t revokes=%d", assigned, revoked, relays.revokes)
	}
}

// A replica without an advertised ICE address cannot get a relay: the session is refused and
// its hold released before any ticket exists.
func TestPgWebRTCRelayNeedsTheWorkerICEAddress(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	_, relays := realRelay(t)
	f := newWebRTCFixture(t, ctx, "webrtc", relays)
	if _, err := f.s.pool.Exec(ctx, "UPDATE app_replicas SET ice_address=NULL"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.CreateWebRTCSession(ctx, f.grant(t, ctx), f.app); !errors.Is(err, appcontrol.ErrRelayUnavailable) {
		t.Fatalf("relay without a worker ICE address: %v", err)
	}
}

// relayMedia allocates through the session relay with its own credential and exchanges one
// datagram with the worker ICE address.
func relayMedia(t *testing.T, ice appcontrol.ICEConfiguration, peer string) (net.PacketConn, net.Addr) {
	t.Helper()
	server := strings.TrimPrefix(ice.ICEServers[0].URLs[0], "turn:")
	server = server[:strings.Index(server, "?")]
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	client, err := turn.NewClient(&turn.ClientConfig{
		STUNServerAddr: server, TURNServerAddr: server, Conn: conn, RTO: 100 * time.Millisecond,
		Username: ice.ICEServers[0].Username, Password: ice.ICEServers[0].Credential,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Listen(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close(); _ = conn.Close() })
	relayed, err := client.Allocate()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = relayed.Close() })
	to, err := net.ResolveUDPAddr("udp4", peer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := relayed.WriteTo([]byte("media"), to); err != nil {
		t.Fatal(err)
	}
	if err := relayed.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	if n, _, err := relayed.ReadFrom(buf); err != nil || string(buf[:n]) != "media" {
		t.Fatalf("media through the session relay: %q %v", buf[:n], err)
	}
	return relayed, to
}
