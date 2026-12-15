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
	StartupWarmup      StartupPhase = "application_warmup"

	// Recycle steps. A recycle also reports StartupArtifacts and StartupApplication.
	RecycleStop     StartupPhase = "app_stop"
	RecycleBaseline StartupPhase = "device_baseline"
	// RecycleProcesses begins when device memory is back at its idle baseline and lasts until
	// no compute process remains on the device. Only workers that list compute processes
	// (GPU) report it, so on them device_baseline is the memory release alone (Plan 26 M2).
	RecycleProcesses StartupPhase = "device_processes"
	RecycleReplace   StartupPhase = "container_replacement"
)

// RecycleObserver is told each recycle step as it begins. It only times the recycle, so it
// returns nothing and can never fail one.
type RecycleObserver func(context.Context, StartupPhase)

// StartupObserver checkpoints the next phase before the worker enters it.
type StartupObserver func(context.Context, StartupPhase) error

var (
	ErrStartupProcessExited = errors.New("engine supervisor: engine exited during startup")
	ErrStartupHealthTimeout = errors.New("engine supervisor: engine not healthy before startup deadline")
	ErrStartupWarmupFailed  = errors.New("app replica: warmup did not complete successfully")
)
