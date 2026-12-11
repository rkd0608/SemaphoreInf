package appapi

import (
	"context"
	"errors"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"testing"
)

type profileVerifierFunc func(context.Context, appdir.WorkerChallenge, string) (appdir.WorkerRoute, error)

func (f profileVerifierFunc) VerifyWorker(ctx context.Context, q appdir.WorkerChallenge, proof string) (appdir.WorkerRoute, error) {
	return f(ctx, q, proof)
}
func TestWorkerProfileRegistryRoutesExactIdentityWithinOneProvider(t *testing.T) {
	profiles := map[string]WorkerIdentityVerifier{}
	for _, id := range []string{"cloud:image-zone-a", "cloud:image-zone-b"} {
		profiles[id] = profileVerifierFunc(func(_ context.Context, q appdir.WorkerChallenge, proof string) (appdir.WorkerRoute, error) {
			if q.ProfileID != id || proof != id {
				return appdir.WorkerRoute{}, errors.New("wrong profile")
			}
			return appdir.WorkerRoute{Host: id}, nil
		})
	}
	v, err := NewWorkerProfileRegistry(profiles)
	if err != nil {
		t.Fatal(err)
	}
	delete(profiles, "cloud:image-zone-a")
	for _, id := range []string{"cloud:image-zone-a", "cloud:image-zone-b"} {
		if route, err := v.VerifyWorker(t.Context(), appdir.WorkerChallenge{ProfileID: id}, id); err != nil || route.Host != id {
			t.Fatalf("profile %s %+v %v", id, route, err)
		}
	}
	if _, err := v.VerifyWorker(t.Context(), appdir.WorkerChallenge{ProfileID: "cloud:unregistered"}, "cloud:image-zone-a"); err == nil {
		t.Fatal("unknown profile accepted")
	}
}
