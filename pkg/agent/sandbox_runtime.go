package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/semaphoreinf/platform/pkg/agent/snapshot"
)

// SandboxRuntimeEnv names the Docker runtime that customer GPU containers on shared hosts run
// under (ADR-131; ADR-153 and ADR-127 Amended, 2026-12-18): "runsc" is gVisor with nvproxy,
// registered in /etc/docker/daemon.json by provision-snapshot.sh (`runsc install`). Unset
// keeps every container on Docker's default runtime, as today.
const SandboxRuntimeEnv = "SEMAFORE_GPU_SANDBOX_RUNTIME"

// NvproxyDriverOverrideEnv=1 admits a host driver outside the nvproxy policy (the fleet's
// 595.112.13 runs on the 595.112.07 ABI; 595.112.07 runs natively); NvproxyDriverVersionEnv
// is the ABI forced on such a driver. Both are operator decisions, never defaults.
const (
	NvproxyDriverOverrideEnv = "SEMAFORE_NVPROXY_DRIVER_OVERRIDE"
	NvproxyDriverVersionEnv  = "SEMAFORE_NVPROXY_DRIVER_VERSION"
)

var dockerRuntimeNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// SandboxRuntime is the worker's choice of sandbox runtime. The zero value is off.
type SandboxRuntime struct {
	// Docker is the runtime name registered with dockerd, e.g. "runsc".
	Docker string
	// Nvproxy decides the --nvproxy-driver-version the runtime must be registered with.
	Nvproxy snapshot.NvproxyPolicy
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
	override := strings.TrimSpace(os.Getenv(NvproxyDriverOverrideEnv)) == "1"
	return SandboxRuntime{Docker: v, Nvproxy: snapshot.NvproxyPolicy{
		Override: override, OverrideABI: strings.TrimSpace(os.Getenv(NvproxyDriverVersionEnv)),
	}}, nil
}

// CheckHost runs before the worker accepts sandboxed containers: the host driver must pass
// the nvproxy policy, and the runtime dockerd registered (/etc/docker/daemon.json) must carry
// exactly the --nvproxy-driver-version the policy chose (none for a natively listed driver).
func (s SandboxRuntime) CheckHost(hostDriver string, daemonJSON []byte) (snapshot.NvproxyChoice, error) {
	if !s.Enabled() {
		return snapshot.NvproxyChoice{}, nil
	}
	c, err := s.Nvproxy.Resolve(hostDriver)
	if err != nil {
		return snapshot.NvproxyChoice{}, fmt.Errorf("agent: sandbox runtime: %w", err)
	}
	var daemon struct {
		Runtimes map[string]struct {
			RuntimeArgs []string `json:"runtimeArgs"`
		} `json:"runtimes"`
	}
	if err := json.Unmarshal(daemonJSON, &daemon); err != nil {
		return snapshot.NvproxyChoice{}, fmt.Errorf("agent: decode docker daemon config: %w", err)
	}
	rt, ok := daemon.Runtimes[s.Docker]
	if !ok {
		return snapshot.NvproxyChoice{}, fmt.Errorf("agent: docker has no runtime %q registered", s.Docker)
	}
	flags, err := nvproxyDriverFlags(rt.RuntimeArgs)
	if err != nil {
		return snapshot.NvproxyChoice{}, fmt.Errorf("agent: runtime %q: %w", s.Docker, err)
	}
	want := []string{}
	if c.Flag != "" {
		want = []string{c.Flag}
	}
	if !slices.Equal(flags, want) {
		return snapshot.NvproxyChoice{}, fmt.Errorf("agent: runtime %q is registered with nvproxy driver version %v, but host driver %s needs %v", s.Docker, flags, hostDriver, want)
	}
	return c, nil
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

// nvproxyDriverFlags returns every --nvproxy-driver-version value in runsc's args, in both the
// "--flag=value" and the split "--flag value" forms (Go's flag package accepts either, with one
// or two dashes).
func nvproxyDriverFlags(args []string) ([]string, error) {
	var flags []string
	for i := 0; i < len(args); i++ {
		name := strings.TrimLeft(args[i], "-")
		if name == args[i] {
			continue // not a flag
		}
		if v, ok := strings.CutPrefix(name, "nvproxy-driver-version="); ok {
			flags = append(flags, v)
			continue
		}
		if name == "nvproxy-driver-version" {
			if i+1 >= len(args) {
				return nil, errors.New("--nvproxy-driver-version has no value")
			}
			flags = append(flags, args[i+1])
			i++
		}
	}
	return flags, nil
}
