package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// SandboxRuntimeEnv names the Docker runtime that customer GPU containers on shared hosts run
// under (ADR-131; ADR-153 and ADR-127 Amended, 2026-12-18): "runsc" is gVisor with nvproxy,
// registered in /etc/docker/daemon.json by provision-snapshot.sh (`runsc install`). Unset
// keeps every container on Docker's default runtime, as today.
const SandboxRuntimeEnv = "SEMAFORE_GPU_SANDBOX_RUNTIME"

var dockerRuntimeNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// SandboxRuntime is the worker's choice of sandbox runtime. The zero value is off.
type SandboxRuntime struct {
	// Docker is the runtime name registered with dockerd, e.g. "runsc".
	Docker string
}

// SandboxRuntimeFromEnv reads SandboxRuntimeEnv.
func SandboxRuntimeFromEnv() (SandboxRuntime, error) {
	v := strings.TrimSpace(os.Getenv(SandboxRuntimeEnv))
	if v == "" {
		return SandboxRuntime{}, nil
	}
	if !dockerRuntimeNameRE.MatchString(v) || v == "runc" {
		return SandboxRuntime{}, fmt.Errorf("agent: %s=%q is not a sandbox runtime name", SandboxRuntimeEnv, v)
	}
	return SandboxRuntime{Docker: v}, nil
}

// Enabled reports whether a sandbox runtime is configured.
func (s SandboxRuntime) Enabled() bool { return s.Docker != "" }

// Applies reports whether a container runs in the sandbox: a customer container with GPUs on
// a shared host. Semafore's catalog engines and dedicated-org hosts keep runc (ADR-131).
func (s SandboxRuntime) Applies(sharedHost, catalogEngine bool, gpus int) bool {
	return s.Enabled() && sharedHost && !catalogEngine && gpus > 0
}

// DockerArgs are the docker create flags for a container the sandbox applies to; nil
// otherwise. The caller adds them beside containerProfileArgs.
func (s SandboxRuntime) DockerArgs(sharedHost, catalogEngine bool, gpus int) []string {
	if !s.Applies(sharedHost, catalogEngine, gpus) {
		return nil
	}
	return []string{"--runtime", s.Docker}
}

// VerifySandboxRuntime checks `docker inspect` output: a container the sandbox applies to
// must run under it, and any other must not run under some other runtime by accident.
func (s SandboxRuntime) VerifySandboxRuntime(inspect []byte, sharedHost, catalogEngine bool, gpus int) error {
	var containers []struct {
		HostConfig struct {
			Runtime string `json:"Runtime"`
		} `json:"HostConfig"`
	}
	if err := json.Unmarshal(inspect, &containers); err != nil {
		return fmt.Errorf("agent: decode container inspection: %w", err)
	}
	if len(containers) != 1 {
		return errors.New("agent: container inspection must describe one container")
	}
	got := containers[0].HostConfig.Runtime
	if s.Applies(sharedHost, catalogEngine, gpus) {
		if got != s.Docker {
			return fmt.Errorf("agent: customer GPU container on a shared host runs under %q, want sandbox runtime %q", got, s.Docker)
		}
		return nil
	}
	if got != "" && got != "runc" {
		return fmt.Errorf("agent: container runs under unexpected runtime %q", got)
	}
	return nil
}
