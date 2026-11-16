package appdir

import (
	"errors"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

func TestWorkerPrivateRoutePinsWebRTCDestination(t *testing.T) {
	spec := appspec.Spec{Path: "/signal", WebRTC: &appspec.WebRTC{}}
	route := WorkerPrivateRoute{Host: "10.1.2.3", IngressPort: 18443, ICEUDPPort: 18500}
	claim := SlotClaim{Host: route.Host, Port: route.IngressPort, ICEPort: route.ICEUDPPort}
	endpoint, err := route.endpointForClaim(claim, spec)
	if err != nil || endpoint != "https://10.1.2.3:18443/signal" {
		t.Fatalf("gateway endpoint = %q, %v", endpoint, err)
	}
	if addr := replicaICEAddress(spec, endpoint, route.ICEUDPPort); addr != "10.1.2.3:18500" {
		t.Fatalf("TURN destination = %q", addr)
	}
	claim.ICEPort++
	if _, err := route.endpointForClaim(claim, spec); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("worker changed the relay port: %v", err)
	}
	claim.ICEPort, route.ICEUDPPort = 0, 0
	if _, err := route.endpointForClaim(claim, spec); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("WebRTC accepted with no pinned port: %v", err)
	}
	spec.WebRTC = nil
	if _, err := route.endpointForClaim(claim, spec); err != nil {
		t.Fatalf("WebSocket required an ICE port: %v", err)
	}
}
