package appapi

import (
	"context"
	"crypto/subtle"
	"errors"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// LocalWorkerIdentity verifies workers of the local stack's `local` provider (Plan 20). The
// proof is the provider reference the worker runs as, so it carries no authority: anything on
// the host can claim it. Enable it only for a loopback API whose workers share that host,
// never in a hosted deployment, where the provider's own identity document is verified.
type LocalWorkerIdentity struct{}

func (LocalWorkerIdentity) VerifyWorker(_ context.Context, q appdir.WorkerChallenge, proof string) (appdir.WorkerPrivateRoute, error) {
	if q.ProviderRef == "" || subtle.ConstantTimeCompare([]byte(proof), []byte(q.ProviderRef)) != 1 {
		return appdir.WorkerPrivateRoute{}, errors.New("local worker proof names another provider resource")
	}
	return appdir.WorkerPrivateRoute{}, nil
}
