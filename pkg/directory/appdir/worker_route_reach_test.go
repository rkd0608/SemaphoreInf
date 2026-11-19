package appdir

import (
	"errors"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

func TestWorkerRouteReach(t *testing.T) {
	cases := []struct {
		route WorkerRoute
		ok    bool
	}{
		{WorkerRoute{Host: "10.0.1.7", IngressPort: 8443}, true},
		{WorkerRoute{Host: "10.0.1.7", IngressPort: 8443, Public: true}, false}, // a private address is not a public route
		{WorkerRoute{Host: "203.0.113.9", IngressPort: 8443}, false},           // a public address needs Public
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
