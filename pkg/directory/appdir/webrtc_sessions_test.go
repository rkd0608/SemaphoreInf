package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/gateway"
)

// webrtcFixture is one organization app with a ready replica, a session issuer key and two
// grant-enabled gateways, so attachment can be claimed by a gateway other than the admitter.
type webrtcFixture struct {
	s        *Store
	org, app string
	issuer   string
	owner    string
	replica  string
	agent    Member
	a, b     *Gateway
	// ice is the worker ICE address: a UDP echo standing in for the app media port.
	ice    string
	iceGot chan []byte
}

func newWebRTCFixture(t *testing.T, ctx context.Context, protocol string, relays WebRTCRelays) *webrtcFixture {
	t.Helper()
	s := newOrgRolloutTestStore(t)
	if err := s.Migrate(ctx, "../../../infra/migrations/0017_app_session_grants.sql", "../../../infra/migrations/0108_realtime_grants.sql", "../../../infra/migrations/0023_app_session_duration_policy.sql"); err != nil {
		t.Fatal(err)
	}
	owner, _, err := s.IssueLocalIdentity(ctx, "webrtc-owner", "webrtc-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, owner, "webrtc-org")
	if err != nil {
		t.Fatal(err)
	}
	const app = "echo"
	var section *appspec.WebRTC
	if protocol == "webrtc" {
		section = &appspec.WebRTC{ICEUDPPort: 40000}
	}
	_, raw := echoSpecAs(t, protocol, section)
	spec, err := ParseLocalOrgSpec(app, raw)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeployOrgApp(ctx, owner, org.ID, app, raw, digest, nil); err != nil {
		t.Fatal(err)
	}
	key, err := s.IssueOrgAppSessionKey(ctx, owner, org.ID, app, "webrtc-issuer", 300)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := s.Join(ctx, KindAgent, "webrtc-agent", "localhost", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	// The replica's signaling endpoint: an opaque WebSocket echo standing in for the app.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		for {
			kind, data, err := conn.Read(r.Context())
			if err != nil || conn.Write(r.Context(), kind, data) != nil {
				return
			}
		}
	}))
	t.Cleanup(upstream.Close)
	host, portText, err := net.SplitHostPort(strings.TrimPrefix(upstream.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	dir := LocalRolloutDirectory{Store: s, App: app}
	media, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = media.Close() })
	iceGot := make(chan []byte, 16)
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := media.ReadFrom(buf)
			if err != nil {
				return
			}
			iceGot <- append([]byte(nil), buf[:n]...)
			_, _ = media.WriteTo(buf[:n], from)
		}
	}()
	icePort := media.LocalAddr().(*net.UDPAddr).Port
	_, replica, ok, err := dir.ClaimSlot(ctx, agent, SlotClaim{ReplicaID: "webrtc-replica", Host: host, Port: port, ICEPort: icePort})
	if err != nil || !ok {
		t.Fatalf("claim replica: %t %v", ok, err)
	}
	if err := dir.Transition(ctx, agent, replica.ID, StateStarting, StateReady); err != nil {
		t.Fatal(err)
	}
	gateway := func(id string) *Gateway {
		g, err := NewGateway(ctx, GatewayConfig{Store: s, ID: id, TTL: time.Minute, SessionGrants: true, Relays: relays})
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	return &webrtcFixture{
		s: s, org: org.ID, app: app, issuer: key.Token, owner: owner, replica: replica.ID, agent: agent,
		a: gateway("webrtc-gw-a"), b: gateway("webrtc-gw-b"),
		ice: net.JoinHostPort(host, strconv.Itoa(icePort)), iceGot: iceGot,
	}
}

func (f *webrtcFixture) grant(t *testing.T, ctx context.Context) string {
	t.Helper()
	grant, err := f.s.IssueSessionGrant(ctx, f.issuer, f.org, f.app, 600)
	if err != nil {
		t.Fatal(err)
	}
	return grant.Token
}

type webrtcSettlement struct {
	held               int
	replicaState       string
	sessionState       string
	reason             string
	started            bool
	usage, attachments int
}

func (f *webrtcFixture) settlement(t *testing.T, ctx context.Context, session string) webrtcSettlement {
	t.Helper()
	var out webrtcSettlement
	if err := f.s.pool.QueryRow(ctx, `
SELECT r.held, r.state, s.state, COALESCE(s.end_reason,''), s.started_at IS NOT NULL,
       (SELECT count(*) FROM app_usage WHERE session_id=s.session_id),
       (SELECT count(*) FROM app_webrtc_attachments WHERE session_id=s.session_id)
FROM app_sessions s JOIN app_replicas r USING (replica_id) WHERE s.session_id=$1`, session).
		Scan(&out.held, &out.replicaState, &out.sessionState, &out.reason, &out.started, &out.usage, &out.attachments); err != nil {
		t.Fatal(err)
	}
	return out
}

func randomTicket() string {
	return appcontrol.AttachTicketPrefix + strings.Repeat("ab", 32)
}

// A grant redeemed at the WebRTC endpoint reserves the slot and returns a one-use ticket in
// the same transaction. Any live gateway claims it exactly once; metering starts at connect.
func TestPgWebRTCSessionAttachesOnceThroughAnyGateway(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	f := newWebRTCFixture(t, ctx, "webrtc", nil)
	grant := f.grant(t, ctx)
	before := time.Now()
	session, err := f.a.CreateWebRTCSession(ctx, grant, f.app)
	if err != nil {
		t.Fatal(err)
	}
	if len(session.SessionID) != 32 || !strings.HasPrefix(session.AttachTicket, appcontrol.AttachTicketPrefix) ||
		len(session.AttachTicket) != len(appcontrol.AttachTicketPrefix)+64 {
		t.Fatalf("session %+v", session)
	}
	if window := session.AttachExpiresAt.Sub(before); window < 29*time.Second || window > 31*time.Second {
		t.Fatalf("attach window %s", window)
	}
	if session.ICE.ICEServers == nil || len(session.ICE.ICEServers) != 0 || session.ICE.ICETransportPolicy != "" {
		t.Fatalf("default ICE configuration %+v", session.ICE)
	}
	if got := f.settlement(t, ctx, session.SessionID); got.held != 1 || got.sessionState != "admitted" || got.started || got.attachments != 1 {
		t.Fatalf("admission: %+v", got)
	}
	if _, err := f.a.CreateWebRTCSession(ctx, grant, f.app); !errors.Is(err, appcontrol.ErrSessionGrant) {
		t.Fatalf("grant redeemed twice: %v", err)
	}
	for name, attempt := range map[string][3]string{
		"unknown ticket":    {randomTicket(), f.app, session.SessionID},
		"malformed ticket":  {"wa_nothex", f.app, session.SessionID},
		"grant as ticket":   {grant, f.app, session.SessionID},
		"other session":     {session.AttachTicket, f.app, strings.Repeat("0", 32)},
		"other app":         {session.AttachTicket, "other", session.SessionID},
		"empty session":     {session.AttachTicket, f.app, ""},
		"ticket prefix too": {strings.ToUpper(session.AttachTicket), f.app, session.SessionID},
	} {
		if _, err := f.b.AttachWebRTC(ctx, attempt[0], attempt[1], attempt[2]); !errors.Is(err, appcontrol.ErrSessionGrant) {
			t.Fatalf("%s accepted: %v", name, err)
		}
	}

	// Two gateways race for the same ticket: exactly one attaches.
	var wg sync.WaitGroup
	leases := make([]appcontrol.Lease, 2)
	errs := make([]error, 2)
	for i, g := range []*Gateway{f.a, f.b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			leases[i], errs[i] = g.AttachWebRTC(ctx, session.AttachTicket, f.app, session.SessionID)
		}()
	}
	wg.Wait()
	winner := -1
	for i, err := range errs {
		switch {
		case err == nil:
			if winner >= 0 {
				t.Fatal("both gateways attached the same ticket")
			}
			winner = i
		case !errors.Is(err, appcontrol.ErrSessionGrant):
			t.Fatalf("losing attach: %v", err)
		}
	}
	if winner < 0 {
		t.Fatalf("no gateway attached: %v", errs)
	}
	g, lease := []*Gateway{f.a, f.b}[winner], leases[winner]
	if lease.SessionID != session.SessionID || lease.ReplicaID != f.replica+":1" || lease.Endpoint == "" ||
		lease.MaxDuration <= 0 || lease.MaxDuration > 600*time.Second {
		t.Fatalf("attached lease %+v", lease)
	}
	if _, err := f.b.AttachWebRTC(ctx, session.AttachTicket, f.app, session.SessionID); !errors.Is(err, appcontrol.ErrSessionGrant) {
		t.Fatalf("ticket replayed: %v", err)
	}
	if got := f.settlement(t, ctx, session.SessionID); got.started || got.sessionState != "admitted" {
		t.Fatalf("metered before connect: %+v", got)
	}
	if err := g.BeginUpstream(ctx, lease, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := g.Connected(ctx, lease); err != nil {
		t.Fatal(err)
	}
	if got := f.settlement(t, ctx, session.SessionID); !got.started || got.sessionState != "connected" {
		t.Fatalf("connect: %+v", got)
	}
	if err := g.Release(ctx, lease, "client_closed", true); err != nil {
		t.Fatal(err)
	}
	if got := f.settlement(t, ctx, session.SessionID); got.held != 0 || got.usage != 1 || got.reason != "client_closed" {
		t.Fatalf("settlement: %+v", got)
	}
}

// The handshake clock of an attached session starts at its claim, not its admission, so a
// client that attaches late in its window still has the full time to connect.
func TestPgWebRTCHandshakeIsTimedFromTheClaim(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	f := newWebRTCFixture(t, ctx, "webrtc", nil)
	session, err := f.a.CreateWebRTCSession(ctx, f.grant(t, ctx), f.app)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(ctx, "UPDATE app_sessions SET admitted_at=now()-interval '29 seconds' WHERE session_id=$1", session.SessionID); err != nil {
		t.Fatal(err)
	}
	lease, err := f.b.AttachWebRTC(ctx, session.AttachTicket, f.app, session.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(ctx, "UPDATE app_sessions SET admitted_at=now()-interval '45 seconds' WHERE session_id=$1", session.SessionID); err != nil {
		t.Fatal(err)
	}
	member, _ := f.b.current()
	if err := f.s.sweepAbandonedGrants(ctx, member); err != nil {
		t.Fatal(err)
	}
	if err := f.b.BeginUpstream(ctx, lease, 10*time.Second); err != nil {
		t.Fatalf("dial after a late attach: %v", err)
	}
	if _, err := f.s.pool.Exec(ctx, "UPDATE app_webrtc_attachments SET claimed_at=now()-interval '31 seconds' WHERE session_id=$1", session.SessionID); err != nil {
		t.Fatal(err)
	}
	if err := f.b.Connected(ctx, lease); !errors.Is(err, ErrFenced) {
		t.Fatalf("expired attached handshake connected: %v", err)
	}
	if err := f.s.sweepAbandonedGrants(ctx, member); err != nil {
		t.Fatal(err)
	}
	if got := f.settlement(t, ctx, session.SessionID); got.reason != "handshake_timeout" || got.held != 0 ||
		got.replicaState != StateDraining || got.usage != 0 {
		t.Fatalf("abandoned attached handshake: %+v", got)
	}
}

// An unattached session expires after its window and gives its slot back. Nothing reached
// the replica, so it is not recycled, and nothing is metered.
func TestPgWebRTCAbandonedAttachReleasesTheHold(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	f := newWebRTCFixture(t, ctx, "webrtc", nil)
	session, err := f.a.CreateWebRTCSession(ctx, f.grant(t, ctx), f.app)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(ctx, "UPDATE app_webrtc_attachments SET attach_deadline=now()-interval '1 second' WHERE session_id=$1", session.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.b.AttachWebRTC(ctx, session.AttachTicket, f.app, session.SessionID); !errors.Is(err, appcontrol.ErrSessionGrant) {
		t.Fatalf("expired ticket attached: %v", err)
	}
	// Any grant-enabled gateway settles it, not only the admitting one.
	member, _ := f.b.current()
	for range 2 {
		if err := f.s.sweepAbandonedGrants(ctx, member); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.settlement(t, ctx, session.SessionID); got.reason != "attach_timeout" || got.held != 0 ||
		got.replicaState != StateReady || got.usage != 0 || got.started {
		t.Fatalf("abandoned attach: %+v", got)
	}
}

type failingRelays struct{ calls, revokes int }

func (r *failingRelays) SetUp(context.Context, appcontrol.Lease, time.Time) (appcontrol.ICEConfiguration, error) {
	r.calls++
	return appcontrol.ICEConfiguration{}, errors.New("relay pool exhausted")
}

func (r *failingRelays) Revoke(context.Context, string) error { r.revokes++; return nil }

func (r *failingRelays) LastActivity(context.Context, string) (time.Time, error) {
	return time.Time{}, nil
}

// The ticket and ICE configuration are returned only after relay setup; a failed setup
// releases the hold without touching the replica.
func TestPgWebRTCRelaySetupFailureReleasesTheHold(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	relays := &failingRelays{}
	f := newWebRTCFixture(t, ctx, "webrtc", relays)
	session, err := f.a.CreateWebRTCSession(ctx, f.grant(t, ctx), f.app)
	if !errors.Is(err, appcontrol.ErrRelayUnavailable) || session.AttachTicket != "" || relays.calls != 1 {
		t.Fatalf("relay failure: %+v %v calls=%d", session, err, relays.calls)
	}
	var id string
	if err := f.s.pool.QueryRow(ctx, "SELECT session_id FROM app_sessions").Scan(&id); err != nil {
		t.Fatal(err)
	}
	// The refusal names the admitted session, which the usage export lists as unconnected.
	var admitted *appcontrol.AdmittedRefusal
	if !errors.As(err, &admitted) || admitted.SessionID != id {
		t.Fatalf("relay refusal does not name session %s: %v", id, err)
	}
	if got := f.settlement(t, ctx, id); got.reason != "relay_setup_failed" || got.held != 0 ||
		got.replicaState != StateReady || got.usage != 0 {
		t.Fatalf("relay failure settlement: %+v", got)
	}
}

type staticRelays struct{ ice appcontrol.ICEConfiguration }

func (r staticRelays) SetUp(context.Context, appcontrol.Lease, time.Time) (appcontrol.ICEConfiguration, error) {
	return r.ice, nil
}

func (staticRelays) Revoke(context.Context, string) error { return nil }

func (staticRelays) LastActivity(context.Context, string) (time.Time, error) { return time.Time{}, nil }

// The session-scoped configuration from relay setup is returned unchanged.
func TestPgWebRTCReturnsTheRelayConfiguration(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	ice := appcontrol.ICEConfiguration{ICETransportPolicy: "relay", ICEServers: []appcontrol.ICEServer{
		{URLs: []string{"turns:relay.example.test:443?transport=tcp"}, Username: "u", Credential: "c"},
	}}
	f := newWebRTCFixture(t, ctx, "webrtc", staticRelays{ice: ice})
	session, err := f.a.CreateWebRTCSession(ctx, f.grant(t, ctx), f.app)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(session.ICE)
	want, _ := json.Marshal(ice)
	if string(got) != string(want) {
		t.Fatalf("ICE configuration %s, want %s", got, want)
	}
}

// Losing or restarting the admitting gateway does not end a session that is still waiting
// for its attachment: another gateway can claim it within the window.
func TestPgWebRTCUnclaimedSessionOutlivesTheAdmittingGateway(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	f := newWebRTCFixture(t, ctx, "webrtc", nil)
	first, err := f.a.CreateWebRTCSession(ctx, f.grant(t, ctx), f.app)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.a.Leave(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := NewGateway(ctx, f.a.cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if got := f.settlement(t, ctx, first.SessionID); got.sessionState != "admitted" || got.held != 1 {
		t.Fatalf("unclaimed session settled with its gateway: %+v", got)
	}
	lease, err := f.b.AttachWebRTC(ctx, first.AttachTicket, f.app, first.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	// Once claimed, the session belongs to the claiming gateway and ends with it.
	if err := f.b.Leave(ctx); err != nil {
		t.Fatal(err)
	}
	if got := f.settlement(t, ctx, lease.SessionID); got.reason != "gateway_lost" || got.held != 0 {
		t.Fatalf("claimed session after its gateway left: %+v", got)
	}
}

// WebRTC apps are admitted only through the attachment flow, and the WebRTC endpoint only
// admits WebRTC apps. A refused transport leaves the grant unredeemed.
func TestPgWebRTCTransportMismatchKeepsTheGrant(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	media := newWebRTCFixture(t, ctx, "webrtc", nil)
	grant := media.grant(t, ctx)
	if _, err := media.a.AcquireGrant(ctx, grant, media.app); !errors.Is(err, appcontrol.ErrWrongTransport) {
		t.Fatalf("webrtc app admitted on the WebSocket session endpoint: %v", err)
	}
	if _, err := media.a.CreateWebRTCSession(ctx, grant, media.app); err != nil {
		t.Fatalf("grant consumed by a refused transport: %v", err)
	}

	socket := newWebRTCFixture(t, ctx, "websocket", nil)
	grant = socket.grant(t, ctx)
	if _, err := socket.a.CreateWebRTCSession(ctx, grant, socket.app); !errors.Is(err, appcontrol.ErrWrongTransport) {
		t.Fatalf("websocket app admitted on the WebRTC endpoint: %v", err)
	}
	if _, err := socket.a.AcquireGrant(ctx, grant, socket.app); err != nil {
		t.Fatalf("grant consumed by a refused transport: %v", err)
	}
}

func webrtcProxyServer(t *testing.T, g *Gateway) *httptest.Server {
	t.Helper()
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{Authority: g, Authenticator: g, GrantAuthority: g, WebRTC: g})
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
	return server
}

// End to end on PostgreSQL: a client creates the session through one gateway's HTTP endpoint
// and attaches its signaling WebSocket through another; usage starts at the connected commit.
func TestPgWebRTCAdmissionThroughTwoGatewayProxies(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	f := newWebRTCFixture(t, ctx, "webrtc", nil)
	admitting, attaching := webrtcProxyServer(t, f.a), webrtcProxyServer(t, f.b)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, admitting.URL+"/v1/apps/"+f.app+"/webrtc-sessions", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+f.grant(t, ctx))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var created struct {
		SessionID    string                      `json:"session_id"`
		SignalingURL string                      `json:"signaling_url"`
		AttachTicket string                      `json:"attach_ticket"`
		ICE          appcontrol.ICEConfiguration `json:"ice_configuration"`
	}
	if response.StatusCode != http.StatusCreated || json.NewDecoder(response.Body).Decode(&created) != nil ||
		created.ICE.ICEServers == nil {
		t.Fatalf("create: %d %+v", response.StatusCode, created)
	}
	if got := f.settlement(t, ctx, created.SessionID); got.held != 1 || got.started {
		t.Fatalf("after create: %+v", got)
	}
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(attaching.URL, "http")+created.SignalingURL,
		&websocket.DialOptions{
			Subprotocols: []string{"sema-attach." + created.AttachTicket},
			HTTPHeader:   http.Header{"Origin": {attaching.URL}},
		})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"offer"}`)); err != nil {
		t.Fatal(err)
	}
	if _, data, err := conn.Read(ctx); err != nil || string(data) != `{"type":"offer"}` {
		t.Fatalf("signaling echo %q %v", data, err)
	}
	if got := f.settlement(t, ctx, created.SessionID); !got.started || got.sessionState != "connected" {
		t.Fatalf("after attach: %+v", got)
	}
	if replay, res, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(admitting.URL, "http")+created.SignalingURL,
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + created.AttachTicket}}}); err == nil || res == nil || res.StatusCode != http.StatusUnauthorized {
		if replay != nil {
			_ = replay.CloseNow()
		}
		t.Fatalf("ticket replay through another gateway: %v", err)
	}
	if err := conn.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := f.settlement(t, ctx, created.SessionID)
		if got.sessionState == "ended" {
			if got.usage != 1 || got.held != 0 {
				t.Fatalf("settlement: %+v", got)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("session not settled: %+v", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
