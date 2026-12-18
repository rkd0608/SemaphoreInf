package main

import (
	"testing"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/realtime"
)

// The build registers R4's resolver and billing, with the optional pieces the front door looks
// for: the start ledger on the resolver and the test-key ledger on the billing.
func TestRealtimeServicesAreTheDirectorys(t *testing.T) {
	resolver, billing, err := realtimeServices(&appdir.Store{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := resolver.(appdir.CatalogResolver); !ok {
		t.Fatalf("resolver %T", resolver)
	}
	if _, ok := resolver.(realtime.StartRequests); !ok {
		t.Fatal("the resolver does not record start requests")
	}
	test, ok := billing.(interface {
		TestModeBilling() realtime.SessionBilling
	})
	if !ok {
		t.Fatalf("billing %T has no test-key ledger", billing)
	}
	if _, ok := test.TestModeBilling().(appdir.TestModeBilling); !ok {
		t.Fatalf("test ledger %T", test.TestModeBilling())
	}
	if _, ok := billing.(directoryBilling); !ok {
		t.Fatalf("billing %T", billing)
	}
}
