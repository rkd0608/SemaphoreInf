package appdir

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

func echoSpecAs(t *testing.T, protocol string, webrtc *appspec.WebRTC) (appspec.Spec, []byte) {
	t.Helper()
	raw, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := appspec.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	spec.Protocol, spec.WebRTC = protocol, webrtc
	data, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	return spec, data
}

// Organization revisions are the hosted path: WebRTC needs the ICE section there.
func TestOrgRevisionsRequireTheWebRTCSection(t *testing.T) {
	_, withSection := echoSpecAs(t, "webrtc", &appspec.WebRTC{ICEUDPPort: 40000})
	if spec, err := ParseLocalOrgSpec("echo", withSection); err != nil || spec.WebRTC.ICEUDPPort != 40000 {
		t.Fatalf("webrtc revision with section: %v", err)
	}
	_, without := echoSpecAs(t, "webrtc", nil)
	if _, err := ParseLocalOrgSpec("echo", without); err == nil || !strings.Contains(err.Error(), "ice_udp_port") {
		t.Fatalf("webrtc revision without section: %v", err)
	}
	_, stream := echoSpecAs(t, "http_stream", nil)
	if spec, err := ParseLocalOrgSpec("echo", stream); err != nil || spec.Protocol != "http_stream" {
		t.Fatalf("http_stream revision: %v", err)
	}
	_, websocket := echoSpecAs(t, "websocket", nil)
	if _, err := ParseLocalOrgSpec("echo", websocket); err != nil {
		t.Fatalf("websocket revision: %v", err)
	}
}

// The gateway admits a WebRTC app's signaling WebSocket like any opaque WebSocket session and
// still refuses transports it does not implement.
func TestPgGatewayAdmitsWebRTCSignaling(t *testing.T) {
	s := newTestStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	const tenant = "webrtc-test"
	if _, err := s.CreateTenant(ctx, tenant); err != nil {
		t.Fatal(err)
	}
	g, err := NewGateway(ctx, GatewayConfig{Store: s, ID: "webrtc-gw", TTL: time.Minute, QueueTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := s.Join(ctx, KindAgent, "webrtc-agent", "local", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	serve := func(name, protocol string, webrtc *appspec.WebRTC) {
		t.Helper()
		spec, _ := echoSpecAs(t, protocol, webrtc)
		spec.Name = name
		data, err := json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		digest, err := spec.Digest()
		if err != nil {
			t.Fatal(err)
		}
		r := Replica{ID: name + "-replica", App: name, SpecSHA256: digest, Endpoint: "http://localhost:9999/echo", Capacity: 1}
		if err := s.AddReplica(ctx, agent, r, false); err != nil {
			t.Fatal(err)
		}
		if err := s.Transition(ctx, agent, r.ID, StateStarting, StateReady); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Deploy(ctx, tenant, name, data, digest, nil); err != nil {
			t.Fatal(err)
		}
	}
	serve("media", "webrtc", &appspec.WebRTC{ICEUDPPort: 40000})
	serve("stream", "http_stream", nil)
	lease, err := g.Acquire(ctx, tenant, "media")
	if err != nil || lease.ReplicaID != "media-replica:1" || lease.Endpoint != "http://localhost:9999/echo" {
		t.Fatalf("webrtc signaling lease %+v %v", lease, err)
	}
	if err := g.Release(ctx, lease, "client_closed", false); err != nil {
		t.Fatal(err)
	}
	// CORE-03f: the durable gateway now admits an HTTP-streaming app's lease like any opaque
	// session; the streaming request route in pkg/gateway serves it.
	streamLease, err := g.Acquire(ctx, tenant, "stream")
	if err != nil || streamLease.ReplicaID != "stream-replica:1" {
		t.Fatalf("http_stream lease %+v %v", streamLease, err)
	}
	if err := g.Release(ctx, streamLease, "closed", true); err != nil {
		t.Fatal(err)
	}
}
