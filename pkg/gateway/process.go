package gateway

import (
	"context"

	"github.com/semaphoreinf/platform/pkg/runnerlink"
)

// ProcessMesh retains the local gateway compatibility API; agents use runnerlink directly.
type ProcessMesh = runnerlink.ProcessMesh

func NewProcessMesh(ctx context.Context, name string, args, env []string) (*ProcessMesh, error) {
	return runnerlink.NewProcessMesh(ctx, name, args, env)
}
