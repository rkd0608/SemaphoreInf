package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

const workerRuntimeProbe = `test "$$" -ne 1
read -r inside outside count < /proc/self/uid_map
test "$inside" = 0
test "$outside" -gt 0
test "$count" -gt 0`

// workerGPUProfile is the pinned runtime contract for the first dedicated single-GPU worker.
// Device UUID is discovered on the allocated machine and checked again inside its container.
type workerGPUProfile struct {
	// GPUType is the platform's catalog name for the accelerator ("L40S"); the worker's slot
	// declares it so a revision's placement matches exactly (R7, CORE-02b).
	GPUType          string `json:"gpu_type"`
	DockerVersion    string `json:"docker_version"`
	DriverVersion    string `json:"driver_version"`
	ToolkitVersion   string `json:"toolkit_version"`
	GPUName          string `json:"gpu_name"`
	MinimumMemoryMiB int    `json:"minimum_memory_mib"`
	// GPUCount is explicit for shared-host preflight. Omitted profiles preserve
	// the legacy single-GPU contract and cannot enable a multi-device worker.
	GPUCount int `json:"gpu_count,omitempty"`
}

type workerGPU struct {
	UUID      string
	Name      string
	MemoryMiB int
	Driver    string
}

var gpuUUID = regexp.MustCompile(`^GPU-[a-fA-F0-9]{8}(-[a-fA-F0-9]{4}){3}-[a-fA-F0-9]{12}$`)

func runWorkerPreflight(args []string) error {
	flags := flag.NewFlagSet("sema-app worker-preflight", flag.ContinueOnError)
	profile := flags.String("gpu-profile", "", "pinned single-GPU runtime profile JSON")
	host := flags.Bool("shared-host", false, "verify every GPU in an explicit whole-host profile (does not start a worker)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("worker-preflight takes no positional arguments")
	}
	gpu, err := readWorkerGPUProfile(*profile)
	if err != nil {
		return err
	}
	if *host {
		if gpu == nil || gpu.GPUCount < 1 {
			return errors.New("shared-host preflight requires an explicit GPU count")
		}
		_, err = verifyWorkerHostRuntime(context.Background(), gpu)
	} else {
		_, err = verifyWorkerRuntime(context.Background(), gpu)
	}
	return err
}

func readWorkerGPUProfile(path string) (*workerGPUProfile, error) {
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("worker preflight: open GPU profile: %w", err)
	}
	defer func() { _ = f.Close() }()
	const maxProfileBytes = 4096
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxProfileBytes {
		return nil, errors.New("worker preflight: GPU profile must be a bounded regular file")
	}
	var p workerGPUProfile
	dec := json.NewDecoder(io.LimitReader(f, maxProfileBytes+1))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil || !errors.Is(dec.Decode(new(any)), io.EOF) {
		return nil, errors.New("worker preflight: invalid GPU profile JSON")
	}
	for _, version := range []string{p.GPUType, p.DockerVersion, p.DriverVersion, p.ToolkitVersion} {
		if len(version) > 64 || version == "" || strings.ContainsAny(version, " \r\n\t") {
			return nil, errors.New("worker preflight: pin exact GPU type, runtime, driver and toolkit versions")
		}
	}
	if p.GPUName == "" || len(p.GPUName) > 120 || strings.ContainsAny(p.GPUName, "\r\n,") || p.MinimumMemoryMiB <= 0 || p.GPUCount < 0 || p.GPUCount > agent.MaxGPUs {
		return nil, errors.New("worker preflight: pin the GPU model and minimum memory")
	}
	return &p, nil
}

// verifyWorkerRuntime checks the container runtime a prepared worker needs, and with a GPU
// defaultEnrollTimeout is prepared-worker's enrollment window when the boot script does not
// pass --enroll-timeout; providers with a longer startup grace pass more.
const defaultEnrollTimeout = 3 * time.Minute

// verifyWorkerRuntimeWithRetry gives a freshly booted VM's container stack and GPU driver
// time to become ready: each attempt keeps verifyWorkerRuntime's own 45-second bound, and the
// outer loop retries with backoff until the boot deadline. A worker that fails here would
// otherwise exit and sit dead for the rest of its provision grace (R7 2026-11-24: the
// 45-second single attempt raced the stack on a fresh L40S).
func verifyWorkerRuntimeWithRetry(ctx context.Context, profile *workerGPUProfile) (workerGPU, error) {
	return retryBootStage(ctx, 2*time.Minute, "runtime-verify", func() (workerGPU, error) {
		return verifyWorkerRuntime(ctx, profile)
	})
}

// retryBootStage retries one boot-stage probe with backoff until its deadline, so a freshly
// booted VM's slow dependencies (container stack, GPU driver, control edge) do not kill the
// worker inside its provision grace. The stage name makes each attempt visible in boot logs.
func retryBootStage(ctx context.Context, budget time.Duration, stage string, probe func() (workerGPU, error)) (workerGPU, error) {
	deadline := time.Now().Add(budget)
	wait := time.Second
	for {
		device, err := probe()
		if err == nil {
			return device, nil
		}
		if ctx.Err() != nil || time.Now().Add(wait).After(deadline) {
			return workerGPU{}, err
		}
		slog.Warn("worker boot stage", "stage", stage, "status", "retrying",
			"error", err, "retry_in", wait.String())
		select {
		case <-ctx.Done():
			return workerGPU{}, err
		case <-time.After(wait):
		}
		wait = min(2*wait, 15*time.Second)
	}
}

// profile the exact pinned accelerator: versions, one host device, and the same device injected
// inside a container through the platform's GPU contract (--gpus device=<uuid>, the injection
// app replicas request). It returns the attested device the worker's slot is built from.
func verifyWorkerRuntime(ctx context.Context, profile *workerGPUProfile) (workerGPU, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	remapped, err := dockerUsernsRemap(ctx)
	if err != nil {
		return workerGPU{}, fmt.Errorf("worker preflight: user namespace check: %w", err)
	}
	if !remapped {
		return workerGPU{}, errors.New("worker preflight: Docker user-namespace remapping is required")
	}
	// Use the same pre-pulled trusted helper as the app worker. The probe uses a local
	// image, no network, no mount or credential, and leaves no running container.
	probe := []string{
		"run", "--rm", "--pull=never", "--network=none", "--init",
		"--platform", appspec.ExactImagePlatform, "--security-opt=no-new-privileges",
	}
	if _, err := workerPreflightCommand(ctx, "docker", append(probe, "--entrypoint", "/bin/sh",
		agent.WorkerHelperImage, "-ec", workerRuntimeProbe)...); err != nil {
		return workerGPU{}, errors.New("worker preflight: container init or effective UID mapping failed")
	}
	if profile == nil {
		return workerGPU{}, nil
	}
	return verifyWorkerGPU(ctx, profile, probe)
}

func verifyWorkerGPU(ctx context.Context, p *workerGPUProfile, probe []string) (workerGPU, error) {
	if p.GPUCount > 1 {
		return workerGPU{}, errors.New("single-GPU worker cannot use a multi-device host profile")
	}
	devices, err := verifyWorkerGPUInventory(ctx, p, 1, probe)
	if err != nil {
		return workerGPU{}, err
	}
	return devices[0], nil
}

// This preflight is separate from prepared-worker's single-device slot layout.
// Success attests local device/runtime exposure; it does not enroll a host, prove
// provider boot-image identity, or authorize shared application execution.
func verifyWorkerHostRuntime(ctx context.Context, p *workerGPUProfile) ([]workerGPU, error) {
	if p == nil || p.GPUCount < 1 || p.GPUCount > agent.MaxGPUs {
		return nil, errors.New("host GPU count is missing or unsupported")
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	// Reuse the CPU runtime/userns/init checks before any accelerator probe.
	if _, err := verifyWorkerRuntime(ctx, nil); err != nil {
		return nil, err
	}
	probe := []string{"run", "--rm", "--pull=never", "--network=none", "--init", "--platform", appspec.ExactImagePlatform, "--security-opt=no-new-privileges"}
	return verifyWorkerGPUInventory(ctx, p, p.GPUCount, probe)
}

func verifyWorkerGPUInventory(ctx context.Context, p *workerGPUProfile, count int, probe []string) ([]workerGPU, error) {
	docker, err := workerPreflightCommand(ctx, "docker", "version", "--format", "{{.Server.Version}}")
	if err != nil || strings.TrimSpace(docker) != p.DockerVersion {
		return nil, errors.New("worker preflight: Docker version differs from the GPU profile")
	}
	ctk, err := workerPreflightCommand(ctx, "nvidia-ctk", "--version")
	first, _, _ := strings.Cut(ctk, "\n")
	if err != nil || strings.TrimSpace(first) != "NVIDIA Container Toolkit CLI version "+p.ToolkitVersion {
		return nil, errors.New("worker preflight: NVIDIA toolkit version differs from the GPU profile")
	}
	query := []string{"--query-gpu=uuid,name,memory.total,driver_version", "--format=csv,noheader,nounits"}
	raw, err := workerPreflightCommand(ctx, "nvidia-smi", query...)
	if err != nil {
		return nil, errors.New("worker preflight: host GPU inventory unavailable")
	}
	hosts, err := readWorkerGPUs(raw, count)
	if err != nil {
		return nil, errors.New("worker preflight: host GPU inventory differs from the pinned profile")
	}
	for _, host := range hosts {
		if host.Name != p.GPUName || host.MemoryMiB < p.MinimumMemoryMiB || host.Driver != p.DriverVersion {
			return nil, errors.New("worker preflight: host GPU inventory differs from the pinned profile")
		}
		// The platform's GPU injection contract is --gpus device=<uuid> (app_replica.go): the legacy
		// NVIDIA runtime hook runs as host root and is compatible with userns-remapped containers.
		// CDI --device is not: its createContainer hook cannot read the OCI bundle under a user
		// namespace (NVIDIA container toolkit issue 648), so the platform never requests CDI devices.
		args := append(append([]string(nil), probe...), "--gpus", "device="+host.UUID, "--entrypoint", "nvidia-smi", agent.WorkerHelperImage)
		raw, err = workerPreflightCommand(ctx, "docker", append(args, query...)...)
		if err != nil {
			return nil, errors.New("worker preflight: Docker could not start the exact GPU device probe")
		}
		inside, err := readWorkerGPU(raw)
		if err != nil || inside != host {
			return nil, errors.New("worker preflight: container did not expose the exact host GPU")
		}
	}
	return hosts, nil
}

func readWorkerGPU(raw string) (workerGPU, error) {
	devices, err := readWorkerGPUs(raw, 1)
	if err != nil {
		return workerGPU{}, err
	}
	return devices[0], nil
}

func readWorkerGPUs(raw string, expected int) ([]workerGPU, error) {
	if expected < 1 || expected > agent.MaxGPUs || len(raw) > 16<<10 {
		return nil, errors.New("invalid GPU inventory bound")
	}
	r := csv.NewReader(strings.NewReader(raw))
	r.FieldsPerRecord = 4
	r.TrimLeadingSpace = true
	devices := []workerGPU{}
	seen := map[string]bool{}
	for {
		fields, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, errors.New("invalid GPU inventory")
		}
		name, driver := strings.TrimSpace(fields[1]), strings.TrimSpace(fields[3])
		memory, err := strconv.Atoi(strings.TrimSpace(fields[2]))
		key := strings.ToLower(fields[0])
		if err != nil || memory <= 0 || !gpuUUID.MatchString(fields[0]) || name == "" || driver == "" || seen[key] {
			return nil, errors.New("invalid or duplicate GPU identity")
		}
		seen[key] = true
		devices = append(devices, workerGPU{fields[0], name, memory, driver})
		if len(devices) > expected {
			return nil, errors.New("GPU inventory has extra devices")
		}
	}
	if len(devices) != expected {
		return nil, errors.New("GPU inventory has missing devices")
	}
	return devices, nil
}

type preflightOutput struct {
	buffer   bytes.Buffer
	overflow bool
}

func (b *preflightOutput) Len() int       { return b.buffer.Len() }
func (b *preflightOutput) String() string { return b.buffer.String() }
func (b *preflightOutput) Bytes() []byte  { return b.buffer.Bytes() }

func (b *preflightOutput) Write(p []byte) (int, error) {
	const max = 64 << 10
	if len(p) > max-b.Len() {
		b.overflow = true
		remaining := max - b.Len()
		_, _ = b.buffer.Write(p[:remaining])
		return remaining, errors.New("preflight command output exceeds bound")
	}
	return b.buffer.Write(p)
}

func workerPreflightCommand(ctx context.Context, name string, args ...string) (string, error) {
	var out, stderr preflightOutput
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	err := cmd.Run()
	if out.overflow || stderr.overflow {
		return "", errors.New("worker preflight: command output exceeds bound")
	}
	if err != nil {
		// Surface the command's own stderr: a bare exit code once turned a one-line Docker
		// error into three burned GPU bakes.
		var exit *exec.ExitError
		if errors.As(err, &exit) && stderr.Len() > 0 {
			detail := stderr.Bytes()
			if len(detail) > 400 {
				detail = detail[len(detail)-400:]
			}
			return out.String(), fmt.Errorf("%w: %s", err, bytes.TrimSpace(detail))
		}
	}
	return out.String(), err
}
