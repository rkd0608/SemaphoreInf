package main

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/gateway"
	"github.com/semaphoreinf/platform/pkg/realtime"
)

// realtimeServices builds Plan 39 R4's model resolver and session billing for the /v1/realtime
// front door. It is nil until R4 registers it, so --realtime refuses to start rather than
// serve catalog sessions that nothing resolves or bills.
var realtimeServices func(*appdir.Store) (realtime.Resolver, realtime.SessionBilling, error)

var errRealtimeUnavailable = errors.New("--realtime needs the model resolver and session billing (Plan 39 R4), which this build does not include")

// newRealtimeFrontDoor builds the off-by-default /v1/realtime front door (ADR-151) over proxy.
// Client secrets are minted and redeemed through the directory's session grants.
func newRealtimeFrontDoor(store *appdir.Store, proxy *gateway.AppProxy) (*gateway.RealtimeProxy, error) {
	if realtimeServices == nil {
		return nil, errRealtimeUnavailable
	}
	resolver, billing, err := realtimeServices(store)
	if err != nil {
		return nil, fmt.Errorf("realtime services: %w", err)
	}
	creds := appdir.RealtimeCredentials{Store: store}
	return gateway.NewRealtimeProxy(gateway.RealtimeConfig{
		Proxy: proxy, Credentials: creds, Grants: creds, Resolver: resolver, Billing: billing,
	})
}

// realtimeRouter sends /v1/realtime paths to the front door and everything else to the app
// proxy, whose drain and idle the front door's sessions share.
type realtimeRouter struct {
	drainingProxy
	front http.Handler
}

func (h realtimeRouter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if gateway.IsRealtimePath(r.URL.Path) {
		h.front.ServeHTTP(w, r)
		return
	}
	h.drainingProxy.ServeHTTP(w, r)
}
