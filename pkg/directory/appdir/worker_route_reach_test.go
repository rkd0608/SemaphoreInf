package appdir

import (
	"errors"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

func TestWorkerRouteReach(t *testing.T) {
	cases := []struct {
		route WorkerRoute
		ok    bool
	}{
		{WorkerRoute{Host: "10.0.1.7", IngressPort: 8443}, true},
		{WorkerRoute{Host: "10.0.1.7", IngressPort: 8443, Public: true}, false}, // a private address is not a public route
		{WorkerRoute{Host: "203.0.113.9", IngressPort: 8443}, false},            // a public address needs Public
		{WorkerRoute{Host: "203.0.113.9", IngressPort: 8443, ICEUDPPort: 40000, Public: true}, true},
		{WorkerRoute{Host: "2001:db8::5", IngressPort: 8443, Public: true}, true},
		{WorkerRoute{Host: "127.0.0.1", IngressPort: 8443, Public: true}, false},
		{WorkerRoute{Host: "169.254.169.254", IngressPort: 8443, Public: true}, false},
		{WorkerRoute{Host: "0.0.0.0", IngressPort: 8443, Public: true}, false},
		{WorkerRoute{Host: "224.0.0.1", IngressPort: 8443, Public: true}, false},
		{WorkerRoute{Host: "::ffff:203.0.113.9", IngressPort: 8443, Public: true}, false},
		{WorkerRoute{Host: "worker.example.com", IngressPort: 8443, Public: true}, false},
		{WorkerRoute{Host: "203.0.113.9", IngressPort: 8443, ICEUDPPort: 8443, Public: true}, false},
		{WorkerRoute{Host: "203.0.113.9", IngressPort: 0, Public: true}, false},
	}
	for _, c := range cases {
		if err := c.route.Validate(); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.route, err)
		}
	}
}

type capsOnly struct {
	PreparedRevisionProvider
	caps PreparedWorkerCapabilities
}

func (c capsOnly) PreparedWorkerCapabilities() PreparedWorkerCapabilities { return c.caps }

func TestPreparedPlacementAcceptsGatewayOnlyIngress(t *testing.T) {
	spec := appspec.Spec{Protocol: "websocket"}
	base := PreparedWorkerCapabilities{VMIsolation: true, InstanceIdentity: true, CustomImages: true}
	for _, c := range []struct {
		caps PreparedWorkerCapabilities
		ok   bool
	}{
		{base, false},
		{func() PreparedWorkerCapabilities { c := base; c.PrivateNetwork = true; return c }(), true},
		{func() PreparedWorkerCapabilities { c := base; c.GatewayOnlyIngress = true; return c }(), true},
	} {
		err := CheckPreparedPlacement(capsOnly{caps: c.caps}, spec)
		if (err == nil) != c.ok || (err != nil && !errors.Is(err, ErrPlacementUnavailable)) {
			t.Errorf("%+v: %v", c.caps, err)
		}
	}
}

// A public route (Nebius, ADR-104) survives storage, is handed back to the worker, and pins the
// address the worker may join from.
func TestPgPublicWorkerRouteIsStoredReturnedAndPinned(t *testing.T) {
	f := newPreparedFleet(t)
	worker, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, fleetApp, f.active(), 2)
	if err != nil {
		t.Fatal(err)
	}
	q, err := f.s.NewWorkerChallenge(f.ctx, worker.ID, "fixture-public-key")
	if err != nil {
		t.Fatal(err)
	}
	route := WorkerRoute{Host: "203.0.113.7", IngressPort: 18443, ICEUDPPort: 18500, Public: true}
	credential, err := f.s.RedeemWorkerChallenge(f.ctx, q, route)
	if err != nil || credential.RouteHost != route.Host {
		t.Fatalf("redeem: %+v %v", credential, err)
	}
	var public bool
	if err := f.s.pool.QueryRow(f.ctx, `SELECT route_public FROM app_worker_enrollment WHERE allocation_id=$1`, worker.ID).Scan(&public); err != nil || !public {
		t.Fatalf("route reach not stored: %t %v", public, err)
	}
	if _, err := f.s.JoinPreparedWorker(f.ctx, worker.ID, credential.Token, "10.0.0.7", time.Minute); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("joined from an address other than the verified one: %v", err)
	}
	if _, err := f.s.JoinPreparedWorker(f.ctx, worker.ID, credential.Token, route.Host, time.Minute); err != nil {
		t.Fatalf("join from the verified public address: %v", err)
	}
}
