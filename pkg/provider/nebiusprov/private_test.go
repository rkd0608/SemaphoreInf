package nebiusprov

import (
	"strings"
	"testing"

	compute "github.com/nebius/gosdk/proto/nebius/compute/v1"
)

func TestPrivateProfileRequiresOutboundLinksAndNoDirectICE(t *testing.T) {
	p := fakeProfile()
	p.Private = true
	if p.Validate() == nil {
		t.Fatal("private dial/ICE profile accepted")
	}
	p.WorkerPath = "link"
	p.ICEUDPPort = 0
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if requestedPublicIP(p) != nil {
		t.Fatal("private create requests a public address")
	}
	script, err := (&Launcher{profile: p, launchKey: fakeLaunchKey}).UserData("cluster-a-0123456789abcdef")
	if err != nil || !strings.Contains(script, "--worker-path link") {
		t.Fatalf("private bootstrap: %v", err)
	}
	public := p
	public.Private = false
	if public.id() == p.id() {
		t.Fatal("public shape shares private profile identity")
	}
}

func TestPrivateIdentityChecksAbsenceOfPublicAddress(t *testing.T) {
	id := newNebiusIdentity(t)
	p := id.verifier.profile
	p.Private = true
	p.WorkerPath = "link"
	p.ICEUDPPort = 0
	verifier, err := NewIdentityVerifier(p, id.f.sdk.Services().Compute().V1().Instance(), fakeLaunchKey)
	if err != nil {
		t.Fatal(err)
	}
	q := id.q
	q.ProfileID = p.id()
	proof := id.Prove(q)
	if _, err = verifier.VerifyWorker(t.Context(), q, proof); err == nil {
		t.Fatal("public VM accepted for private profile")
	}
	id.f.mu.Lock()
	i := id.f.insts[q.ProviderRef]
	i.Spec.NetworkInterfaces[0].PublicIpAddress = nil
	i.Status.NetworkInterfaces[0].PublicIpAddress = nil
	id.f.mu.Unlock()
	route, err := verifier.VerifyWorker(t.Context(), q, proof)
	if err != nil || route.Public || !strings.HasPrefix(route.Host, "10.") {
		t.Fatalf("private identity: %+v %v", route, err)
	}
	id.f.mu.Lock()
	i.Spec.NetworkInterfaces[0].PublicIpAddress = &compute.PublicIPAddress{}
	id.f.mu.Unlock()
	if _, err = verifier.VerifyWorker(t.Context(), q, proof); err == nil {
		t.Fatal("public address request accepted despite missing status")
	}
}
