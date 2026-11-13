package appcontrol

import (
	"context"
	"errors"
)

const MaxReplicaLogBytes = 64 << 10

type StartupPhase string

const (
	StartupSpec        StartupPhase = "spec_validation"
	StartupPull        StartupPhase = "image_pull"
	StartupConfigure   StartupPhase = "worker_configuration"
	StartupArtifacts   StartupPhase = "artifact_verification"
	StartupSecrets     StartupPhase = "secret_delivery"
	StartupCreate      StartupPhase = "container_creation"
	StartupImage       StartupPhase = "image_verification"
	StartupMount       StartupPhase = "mount_verification"
	StartupApplication StartupPhase = "application_startup"
)

// StartupObserver checkpoints the next phase before the worker enters it.
type StartupObserver func(context.Context, StartupPhase) error

var (
	ErrStartupProcessExited = errors.New("engine supervisor: engine exited during startup")
	ErrStartupHealthTimeout = errors.New("engine supervisor: engine not healthy before startup deadline")
)
