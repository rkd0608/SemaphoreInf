package main

import (
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/realtime"
)

// The /v1/realtime front door's model resolver and session billing (Plan 39 R4). Setting them
// turns nothing on: the front door still needs --realtime and the playground route
// SEMA_REALTIME_PLAYGROUND=1.
func init() {
	realtimeServices = func(store *appdir.Store) (realtime.Resolver, realtime.SessionBilling, error) {
		return appdir.CatalogResolver{Store: store}, directoryBilling{RealtimeBilling: store.RealtimeBilling(), test: store.TestModeBilling()}, nil
	}
}

// directoryBilling is the store's credit-ledger billing, with the fake ledger for test keys
// where the front door looks for it.
type directoryBilling struct {
	appdir.RealtimeBilling
	test appdir.TestModeBilling
}

// TestModeBilling is the ledger the front door uses for test-key sessions.
func (b directoryBilling) TestModeBilling() realtime.SessionBilling { return b.test }
