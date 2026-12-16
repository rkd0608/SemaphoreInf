package workerlink

import (
	"crypto/tls"
	"github.com/semaphoreinf/platform/pkg/ingress"
	"net/http"
	"testing"
	"time"
)

func TestRenewedCertificateReconnectsOnTheSameEpoch(t *testing.T) {
	f := newFixture(t)
	front, _ := ingress.NewWorker(app(t), serving("r1", 1))
	identity := f.install(t, front, "renewal-worker", 7)
	gateway, address := startGateway(t, f, liveAll)
	observed := make(chan string, 4)
	verify := gateway.tls.VerifyConnection
	gateway.tls.VerifyConnection = func(state tls.ConnectionState) error {
		if err := verify(state); err != nil {
			return err
		}
		observed <- state.PeerCertificates[0].SerialNumber.String()
		return nil
	}
	startWorker(t, front, address)
	select {
	case <-observed:
	case <-time.After(3 * time.Second):
		t.Fatal("initial TLS link missing")
	}
	waitFor(t, "initial registered link", func() bool { return gateway.Has(identity) })
	old, _, _, _ := front.LinkCredential()
	if nextIdentity := f.install(t, front, "renewal-worker", 7); nextIdentity != identity {
		t.Fatal("renewal changed epoch identity")
	}
	next, _, _, _ := front.LinkCredential()
	if old.Leaf.Equal(next.Leaf) {
		t.Fatal("certificate did not change")
	}
	gateway.mu.Lock()
	for _, link := range gateway.links[identity] {
		_ = link.session.Close()
	}
	gateway.mu.Unlock()
	select {
	case serial := <-observed:
		if serial != next.Leaf.SerialNumber.String() {
			t.Fatal("reconnect used the old certificate")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("renewed epoch did not reconnect")
	}
	waitFor(t, "renewed link registered", func() bool { return gateway.Has(identity) })
	transport := gatewayClient(t, f, gateway).Transport(identity)
	if response, body := get(t, transport, "/renewed", "r1", 1); response.StatusCode != http.StatusOK || body != "app:/renewed" {
		t.Fatalf("renewed link response: %d %q", response.StatusCode, body)
	}
}
