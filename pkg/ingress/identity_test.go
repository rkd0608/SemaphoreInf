package ingress

import "testing"

func TestParseWorkerIdentityRoundTripsAndRefusesLookalikes(t *testing.T) {
	for _, allocation := range []string{"alloc-1", "a b", "x%2Fy"} {
		identity := WorkerIdentity(allocation, 7)
		got, epoch, ok := ParseWorkerIdentity(identity)
		if !ok || got != allocation || epoch != 7 {
			t.Fatalf("%q: %q %d %v", identity, got, epoch, ok)
		}
	}
	for _, bad := range []string{
		GatewayIdentity,
		"semaphore://allocation//epoch/1",
		"semaphore://allocation/a/epoch/",
		"semaphore://allocation/a/epoch/-1",
		"semaphore://allocation/a/epoch/01",
		"semaphore://allocation/a/b/epoch/1",
		"semaphore://allocation/a/epoch/1/extra",
		"https://allocation/a/epoch/1",
	} {
		if IsWorkerIdentity(bad) {
			t.Fatalf("accepted %q", bad)
		}
	}
}
