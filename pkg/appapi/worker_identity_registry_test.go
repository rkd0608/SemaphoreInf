package appapi

import (
	"context"
	"testing"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type verifyWorkerFunc func(context.Context, appdir.WorkerChallenge, string) (appdir.WorkerPrivateRoute, error)

func (f verifyWorkerFunc) VerifyWorker(ctx context.Context, q appdir.WorkerChallenge, proof string) (appdir.WorkerPrivateRoute, error) {
	return f(ctx, q, proof)
}

func TestWorkerIdentityRegistryUsesRecordedProvider(t *testing.T) {
	calls := 0
	route := appdir.WorkerPrivateRoute{Host: "10.1.2.3", IngressPort: 18443}
	verifiers := map[string]WorkerIdentityVerifier{
		"ec2": verifyWorkerFunc(func(_ context.Context, q appdir.WorkerChallenge, proof string) (appdir.WorkerPrivateRoute, error) {
			calls++
			if q.ProfileID != "ec2:fixture" || proof != "another-provider:untrusted-input" {
				t.Fatal("verifier did not receive the stored challenge and opaque proof")
			}
			return route, nil
		}),
	}
	registry, err := NewWorkerIdentityRegistry(verifiers)
	if err != nil {
		t.Fatal(err)
	}
	delete(verifiers, "ec2")
	if got, err := registry.VerifyWorker(t.Context(), appdir.WorkerChallenge{ProfileID: "ec2:fixture"},
		"another-provider:untrusted-input"); err != nil || got != route {
		t.Fatalf("registered verifier route: %+v %v", got, err)
	}
	for _, id := range []string{"other:fixture", "", "ec2", "ec2:"} {
		if _, err := registry.VerifyWorker(t.Context(), appdir.WorkerChallenge{ProfileID: id}, "ec2:proof"); err == nil {
			t.Fatalf("unregistered or malformed profile %q was accepted", id)
		}
	}
	if calls != 1 {
		t.Fatalf("verifier called %d times", calls)
	}
}
