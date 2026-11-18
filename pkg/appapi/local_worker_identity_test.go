package appapi

import (
	"testing"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func TestLocalWorkerIdentityAcceptsOnlyTheChallengedResource(t *testing.T) {
	q := appdir.WorkerChallenge{ProviderRef: "local-alloc-1"}
	if _, err := (LocalWorkerIdentity{}).VerifyWorker(t.Context(), q, "local-alloc-1"); err != nil {
		t.Fatalf("matching proof refused: %v", err)
	}
	for _, proof := range []string{"", "local-alloc-2", "local-alloc-1 "} {
		if _, err := (LocalWorkerIdentity{}).VerifyWorker(t.Context(), q, proof); err == nil {
			t.Errorf("proof %q accepted for %s", proof, q.ProviderRef)
		}
	}
	if _, err := (LocalWorkerIdentity{}).VerifyWorker(t.Context(), appdir.WorkerChallenge{}, ""); err == nil {
		t.Error("a challenge without a provider reference was accepted")
	}
}
